"""Self-contained QEMU VM operator for Ent.

Installed lazily into a running Python server through the JSONL `eval`
channel by ent.core/qemu-vm; it is deliberately NOT part of the bootstrap
program, so the base server carries no QEMU-specific code.

The operator turns a normalised config map into an idempotent
`running` / `stopped` / `absent` VM transition:

  {"name": ..., "state": ..., "image": ..., "memory": ...,
   "cpus": ..., "user": ..., "boot_timeout": ...,
   "cache_dir": ..., "state_dir": ..., "base_dir": ...}

Everything is Python 3 standard library only.
"""

import datetime
import hashlib
import json
import os
import shutil
import signal
import socket
import struct
import subprocess
import tempfile
import time
import urllib.request
from urllib.parse import urlparse

# Subprocesses launched by this Python server process, keyed by PID, so they
# can be reaped promptly when checked or stopped. VMs started here survive the
# server exiting (start_new_session + file-backed stdio).
_SPAWNED_PROCS = {}


def _tail(text, limit=2000):
    text = (text or "").strip()
    if len(text) <= limit:
        return text
    return "..." + text[-limit:]


def _tail_log(vm_dir):
    path = os.path.join(vm_dir, "qemu.log")
    try:
        with open(path, "r", errors="replace") as f:
            return _tail(f.read())
    except OSError:
        return ""


def _run_cmd(args, **kwargs):
    return subprocess.run(args, capture_output=True, text=True, **kwargs)


# ---------------------------------------------------------------------------
# Path resolution


def _resolve_dir(value, base_dir, env_value, xdg_value, *suffixes):
    if value:
        if os.path.isabs(value):
            return os.path.abspath(value)
        base = base_dir or os.getcwd()
        return os.path.abspath(os.path.join(base, value))
    if env_value:
        return os.path.abspath(env_value)
    base = xdg_value or os.path.expanduser("~")
    return os.path.join(base, *suffixes)


def _cache_dir(cfg):
    return _resolve_dir(
        cfg.get("cache_dir"),
        cfg.get("base_dir"),
        os.environ.get("ENT_CACHE_DIR"),
        os.environ.get("XDG_CACHE_HOME") or os.path.expanduser("~/.cache"),
        "ent",
        "images",
    )


def _state_root(cfg):
    return _resolve_dir(
        cfg.get("state_dir"),
        cfg.get("base_dir"),
        os.environ.get("ENT_STATE_DIR"),
        os.environ.get("XDG_DATA_HOME") or os.path.expanduser("~/.local/share"),
        "ent",
        "vms",
    )


def _sanitize_basename(name):
    out = []
    for ch in name or "":
        if ch.isalnum() or ch in "._-":
            out.append(ch)
        else:
            out.append("_")
    return "".join(out) or "image"


def _download_image(cfg, url, parsed):
    cache = _cache_dir(cfg)
    basename = os.path.basename(parsed.path) or "image"
    digest = hashlib.sha256(url.encode("utf-8")).hexdigest()[:16]
    dest = os.path.join(cache, "%s-%s" % (digest, _sanitize_basename(basename)))

    # Fast path: a cached image needs no network access at all.
    if os.path.isfile(dest):
        return os.path.abspath(dest)

    os.makedirs(cache, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix=".ent-download-", dir=cache)
    try:
        with os.fdopen(fd, "wb") as f:
            with urllib.request.urlopen(url) as resp:
                status = getattr(resp, "status", 200)
                if status != 200:
                    raise RuntimeError(
                        "qemu_vm: downloading %s returned HTTP %s" % (url, status)
                    )
                shutil.copyfileobj(resp, f)
            f.flush()
            os.fsync(f.fileno())
        os.replace(tmp, dest)
    except Exception:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise
    return os.path.abspath(dest)


def _resolve_image(cfg):
    image = cfg.get("image")
    if not image:
        raise RuntimeError("qemu_vm: :image is required when :state is running")
    parsed = urlparse(image)
    if parsed.scheme in ("http", "https"):
        return _download_image(cfg, image, parsed)
    path = image
    if not os.path.isabs(path):
        base = cfg.get("base_dir") or os.getcwd()
        path = os.path.join(base, path)
    path = os.path.abspath(path)
    if not os.path.isfile(path):
        raise RuntimeError("qemu_vm: image is not a regular file: %s" % path)
    return path


# ---------------------------------------------------------------------------
# Artifacts


def _ensure_disk(vm_dir, image_path):
    disk = os.path.join(vm_dir, "disk.qcow2")
    if os.path.isfile(disk):
        return disk
    tmp = disk + ".tmp"
    if os.path.exists(tmp):
        os.unlink(tmp)
    result = _run_cmd([
        "qemu-img", "create", "-f", "qcow2", "-F", "qcow2",
        "-b", image_path, tmp,
    ])
    if result.returncode != 0:
        if os.path.exists(tmp):
            os.unlink(tmp)
        raise RuntimeError("qemu_vm: qemu-img create failed: %s" % _tail(result.stderr))
    os.replace(tmp, disk)
    return disk


def _ensure_keys(vm_dir, name):
    key = os.path.join(vm_dir, "id_ed25519")
    pub = key + ".pub"
    created = False
    if not (os.path.isfile(key) and os.path.isfile(pub)):
        for path in (key, pub):
            if os.path.exists(path):
                os.unlink(path)
        result = _run_cmd([
            "ssh-keygen", "-t", "ed25519", "-N", "", "-f", key,
            "-C", "ent-%s" % name,
        ])
        if result.returncode != 0:
            raise RuntimeError("qemu_vm: ssh-keygen failed: %s" % _tail(result.stderr))
        os.chmod(key, 0o600)
        created = True
    return key, pub, created


def _find_iso_tool():
    """Return an installed ISO authoring tool, or None to use the built-in
    writer. xorriso/genisoimage/mkisofs are preferred when present; the
    built-in writer keeps qemu-vm working on hosts that have none."""
    for tool in ("xorriso", "genisoimage", "mkisofs"):
        if shutil.which(tool):
            return tool
    return None


# ---------------------------------------------------------------------------
# Minimal ISO 9660 + Joliet writer
#
# The cloud-init NoCloud datasource identifies its seed by the ISO volume label
# "cidata" and then reads /user-data and /meta-data. This produces exactly that
# image with the standard library alone, so qemu-vm works on hosts without
# xorriso/genisoimage/mkisofs. Joliet carries the real (lower-case, hyphenated)
# file names; Linux's isofs driver prefers it automatically.

_ISO_BLOCK = 2048
_ISO_DCHARS = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_"


def _iso_both16(value):
    return struct.pack("<H", value) + struct.pack(">H", value)


def _iso_both32(value):
    return struct.pack("<I", value) + struct.pack(">I", value)


def _iso_dir_record(extent, size, flags, name, when):
    name_len = len(name)
    length = 33 + name_len + (1 if name_len % 2 == 0 else 0)
    record = bytearray(length)
    record[0] = length
    record[1] = 0
    record[2:10] = _iso_both32(extent)
    record[10:18] = _iso_both32(size)
    record[18:25] = bytes([when.year - 1900, when.month, when.day,
                           when.hour, when.minute, when.second, 0])
    record[25] = flags
    record[28:32] = _iso_both16(1)
    record[32] = name_len
    record[33:33 + name_len] = name
    return bytes(record)


def _iso_directory(entries, when):
    data = bytearray()
    for extent, size, flags, name in entries:
        record = _iso_dir_record(extent, size, flags, name, when)
        # A directory record must not straddle a logical block boundary.
        if len(data) % _ISO_BLOCK + len(record) > _ISO_BLOCK:
            data += b"\x00" * (_ISO_BLOCK - len(data) % _ISO_BLOCK)
        data += record
    if len(data) % _ISO_BLOCK:
        data += b"\x00" * (_ISO_BLOCK - len(data) % _ISO_BLOCK)
    return bytes(data)


def _iso_identifier(longname):
    out = []
    for ch in longname.upper():
        out.append(ch if ch in _ISO_DCHARS else "_")
    name = "".join(out) or "FILE"
    if len(name) > 28:
        name = name[:28]
    return (name + ";1").encode("ascii")


def _iso_path_table(root_lba, big_endian):
    fmt_i = ">I" if big_endian else "<I"
    fmt_h = ">H" if big_endian else "<H"
    data = bytearray()
    data.append(1)                 # root directory identifier length
    data.append(0)                 # extended attribute record length
    data += struct.pack(fmt_i, root_lba)
    data += struct.pack(fmt_h, 1)  # parent directory number
    data.append(0)                 # root identifier
    data.append(0)                 # pad to an even length
    return bytes(data)


def _build_seed_iso(files, volume_label, output_path):
    """Write a small ISO 9660 + Joliet image containing files to output_path.

    files is a mapping of file name to str/bytes content; it is placed in both
    the primary (uppercased, ISO9660) and the Joliet directory trees.
    """
    block = _ISO_BLOCK
    when = datetime.datetime.now(datetime.timezone.utc)

    items = []
    for longname, content in files.items():
        if isinstance(content, str):
            content = content.encode("utf-8")
        items.append((longname, bytes(content)))

    pvd_lba, svd_lba, term_lba = 16, 17, 18
    lpath_lba, mpath_lba = 19, 20
    iso_root_lba = 21

    iso_names = {longname: _iso_identifier(longname) for longname, _ in items}
    joliet_names = {longname: longname.encode("utf-16-be") for longname, _ in items}

    def dir_size(names):
        total = 34 + 34  # "." and ".."
        for name in names:
            total += 33 + len(name) + (1 if len(name) % 2 == 0 else 0)
        rem = total % block
        return total + (block - rem if rem else 0)

    iso_dir_size = dir_size(iso_names.values())
    joliet_dir_size = dir_size(joliet_names.values())
    iso_root_sectors = iso_dir_size // block
    joliet_root_lba = iso_root_lba + iso_root_sectors
    joliet_root_sectors = joliet_dir_size // block

    file_lbas = {}
    cursor = joliet_root_lba + joliet_root_sectors
    for longname, content in items:
        file_lbas[longname] = (cursor, len(content))
        cursor += (len(content) + block - 1) // block
    total_blocks = cursor

    def build_dir(names, self_lba, size):
        entries = [(self_lba, size, 0x02, b"\x00"),
                   (self_lba, size, 0x02, b"\x01")]
        for longname, name in names.items():
            lba, length = file_lbas[longname]
            entries.append((lba, length, 0x00, name))
        return _iso_directory(entries, when)

    iso_root = build_dir(iso_names, iso_root_lba, iso_dir_size)
    joliet_root = build_dir(joliet_names, joliet_root_lba, joliet_dir_size)
    assert len(iso_root) == iso_dir_size
    assert len(joliet_root) == joliet_dir_size

    path_table = _iso_path_table(iso_root_lba, False)
    path_table_size = len(path_table)

    def volume_descriptor(kind, joliet):
        vd = bytearray(block)
        vd[0] = kind
        vd[1:6] = b"CD001"
        vd[6] = 1
        if joliet:
            label = volume_label.encode("utf-16-be")[:32]
            label += b"\x00\x20" * ((32 - len(label)) // 2)
            vd[40:72] = label[:32]
            vd[88:91] = b"%/E"  # Joliet, UCS-2 level 3
            root_lba, root_size = joliet_root_lba, joliet_dir_size
        else:
            vd[40:72] = volume_label.encode("ascii")[:32].ljust(32, b" ")
            root_lba, root_size = iso_root_lba, iso_dir_size
        vd[80:88] = _iso_both32(total_blocks)
        vd[120:124] = _iso_both16(1)  # volume set size
        vd[124:128] = _iso_both16(1)  # volume sequence number
        vd[128:132] = _iso_both16(block)
        vd[132:140] = _iso_both32(path_table_size)
        vd[140:144] = struct.pack("<I", lpath_lba)
        vd[148:152] = struct.pack(">I", mpath_lba)
        vd[156:190] = _iso_dir_record(root_lba, root_size, 0x02, b"\x00", when)
        vd[881] = 1  # file structure version
        return bytes(vd)

    def terminator():
        vd = bytearray(block)
        vd[0] = 255
        vd[1:6] = b"CD001"
        vd[6] = 1
        return bytes(vd)

    image = bytearray()
    image += b"\x00" * (16 * block)  # system area
    image += volume_descriptor(1, False)
    image += volume_descriptor(2, True)
    image += terminator()
    image += path_table.ljust(block, b"\x00")
    image += _iso_path_table(iso_root_lba, True).ljust(block, b"\x00")
    image += iso_root
    image += joliet_root
    for _, content in items:
        image += content
        rem = len(content) % block
        if rem:
            image += b"\x00" * (block - rem)
    if len(image) != total_blocks * block:
        raise RuntimeError(
            "qemu_vm: internal error building seed ISO: %d bytes, expected %d"
            % (len(image), total_blocks * block))

    with open(output_path, "wb") as f:
        f.write(image)
        f.flush()
        os.fsync(f.fileno())
    return output_path


def _ensure_seed(vm_dir, name, user, pubkey, force=False):
    seed = os.path.join(vm_dir, "seed.iso")
    if os.path.isfile(seed) and not force:
        return seed

    seed_dir = os.path.join(vm_dir, "seed")
    os.makedirs(seed_dir, exist_ok=True)
    meta_data = "instance-id: ent-%s\nlocal-hostname: %s\n" % (name, name)
    with open(os.path.join(seed_dir, "meta-data"), "w") as f:
        f.write(meta_data)

    with open(pubkey, "r") as f:
        authorized = f.read().strip()
    user_data = (
        "#cloud-config\n"
        "users:\n"
        "  - name: %s\n"
        "    sudo: ALL=(ALL) NOPASSWD:ALL\n"
        "    shell: /bin/bash\n"
        "    ssh_authorized_keys:\n"
        "      - %s\n"
        "package_update: false\n"
    ) % (user, authorized)
    with open(os.path.join(seed_dir, "user-data"), "w") as f:
        f.write(user_data)

    tmp = seed + ".tmp"
    if os.path.exists(tmp):
        os.unlink(tmp)
    tool = _find_iso_tool()
    if tool is None:
        _build_seed_iso({"meta-data": meta_data, "user-data": user_data},
                        "cidata", tmp)
    else:
        if tool == "xorriso":
            args = ["xorriso", "-as", "mkisofs"]
        else:
            args = [tool]
        args += ["-volid", "cidata", "-joliet", "-rock", "-output", tmp, seed_dir]
        result = _run_cmd(args)
        if result.returncode != 0:
            if os.path.exists(tmp):
                os.unlink(tmp)
            raise RuntimeError("qemu_vm: building %s failed: %s" % (tool, _tail(result.stderr)))
    os.replace(tmp, seed)
    return seed


# ---------------------------------------------------------------------------
# Process identity, liveness, and stop


def _reap(pid):
    proc = _SPAWNED_PROCS.get(pid)
    if proc is None:
        return
    proc.poll()
    if proc.returncode is not None:
        _SPAWNED_PROCS.pop(pid, None)


def _proc_alive(pid, vm_dir):
    if not pid or pid <= 0:
        return False
    try:
        with open("/proc/%d/stat" % pid, "r") as f:
            stat = f.read()
    except OSError:
        return False
    try:
        close = stat.rindex(")")
        state = stat[close + 2]
    except (ValueError, IndexError):
        return False
    if state == "Z":
        return False
    try:
        with open("/proc/%d/cmdline" % pid, "rb") as f:
            cmdline = f.read().decode("utf-8", "replace").replace("\x00", " ")
    except OSError:
        return False
    return os.path.join(vm_dir, "disk.qcow2") in cmdline


def _vm_alive(state, vm_dir):
    pid = (state or {}).get("pid") or 0
    _reap(pid)
    return _proc_alive(pid, vm_dir)


def _stop(pid, vm_dir):
    if not pid or pid <= 0 or not _proc_alive(pid, vm_dir):
        _reap(pid)
        return False
    try:
        os.kill(pid, signal.SIGTERM)
    except ProcessLookupError:
        _reap(pid)
        return False

    deadline = time.time() + 5
    while time.time() < deadline:
        _reap(pid)
        if not _proc_alive(pid, vm_dir):
            return True
        time.sleep(0.1)

    try:
        os.kill(pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    deadline = time.time() + 5
    while time.time() < deadline:
        _reap(pid)
        if not _proc_alive(pid, vm_dir):
            return True
        time.sleep(0.1)
    return True


# ---------------------------------------------------------------------------
# QEMU launch and SSH readiness


def _kvm_available():
    if not os.path.exists("/dev/kvm"):
        return False
    try:
        fd = os.open("/dev/kvm", os.O_RDWR)
        os.close(fd)
        return True
    except OSError:
        return False


def _free_port():
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    try:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]
    finally:
        s.close()


def _port_available(port):
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    try:
        s.bind(("127.0.0.1", port))
        return True
    except OSError:
        return False
    finally:
        s.close()


def _pick_port(saved):
    if saved:
        port = saved.get("port")
        if port and _port_available(port):
            return port
    return _free_port()


def _start_qemu(cfg, vm_dir, disk, seed, port):
    args = [
        "qemu-system-x86_64",
        "-name", "ent-vm-%s" % cfg["name"],
        "-display", "none",
        "-m", cfg["memory"],
        "-smp", str(cfg["cpus"]),
    ]
    if _kvm_available():
        args += ["-enable-kvm", "-cpu", "host"]
    else:
        args += ["-machine", "accel=tcg"]
    args += [
        "-drive", "file=%s,format=qcow2,if=virtio" % disk,
        "-drive", "file=%s,format=raw,media=cdrom,readonly=on" % seed,
        "-nic", "user,model=virtio-net-pci,hostfwd=tcp:127.0.0.1:%d-:22" % port,
    ]

    log_path = os.path.join(vm_dir, "qemu.log")
    log = open(log_path, "ab")
    try:
        proc = subprocess.Popen(
            args,
            stdin=subprocess.DEVNULL,
            stdout=log,
            stderr=log,
            start_new_session=True,
        )
    finally:
        # The child holds its own dup; the parent must not keep the log open.
        log.close()
    _SPAWNED_PROCS[proc.pid] = proc
    return proc


def _ssh_args(host, port, user, key, remote):
    return [
        "ssh",
        "-F", "/dev/null",
        "-o", "StrictHostKeyChecking=no",
        "-o", "UserKnownHostsFile=/dev/null",
        "-o", "IdentitiesOnly=yes",
        "-o", "BatchMode=yes",
        "-o", "ConnectTimeout=5",
        "-p", str(port),
        "-l", user,
        "-i", key,
        "--", host,
    ] + list(remote)


def _wait_ssh(cfg, st, vm_dir, alive, deadline):
    last_ssh_err = ""
    while time.time() < deadline:
        if not alive():
            raise RuntimeError(
                "qemu_vm: QEMU for %s exited before SSH became ready: %s"
                % (cfg["name"], _tail_log(vm_dir))
            )
        remaining = deadline - time.time()
        if remaining <= 0:
            break
        try:
            result = subprocess.run(
                _ssh_args(st["host"], st["port"], st["user"], st["key_path"],
                          ["python3", "--version"]),
                capture_output=True,
                text=True,
                timeout=min(5, remaining),
            )
            if result.returncode == 0:
                return
            last_ssh_err = _tail(result.stderr or result.stdout)
        except subprocess.TimeoutExpired:
            last_ssh_err = "ssh probe timed out"
        time.sleep(0.5)
    details = []
    if last_ssh_err:
        details.append("last ssh error: %s" % last_ssh_err)
    log_tail = _tail_log(vm_dir)
    if log_tail:
        details.append("qemu.log: %s" % log_tail)
    suffix = (": " + "; ".join(details)) if details else ""
    raise RuntimeError(
        "qemu_vm: VM %s did not become SSH-ready within %ss%s"
        % (cfg["name"], cfg.get("boot_timeout", 120), suffix)
    )


# ---------------------------------------------------------------------------
# State transitions


def _read_state(vm_dir):
    path = os.path.join(vm_dir, "state.json")
    if not os.path.isfile(path):
        return None
    try:
        with open(path, "r") as f:
            data = json.load(f)
        return data if isinstance(data, dict) else None
    except (OSError, ValueError):
        return None


def _write_state(vm_dir, state):
    path = os.path.join(vm_dir, "state.json")
    tmp = path + ".tmp"
    with open(tmp, "w") as f:
        json.dump(state, f, sort_keys=True)
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, path)


def _running_result(name, st, changed):
    return {
        "name": name,
        "state": "running",
        "changed": changed,
        "host": st.get("host", "127.0.0.1"),
        "port": st.get("port"),
        "user": st.get("user"),
        "key_path": st.get("key_path"),
    }


def _ensure_running(cfg, vm_dir, name, user):
    saved = _read_state(vm_dir)
    timeout = cfg.get("boot_timeout", 120)

    if saved and _vm_alive(saved, vm_dir):
        # Never spawn a second QEMU against the locked disk.qcow2.
        deadline = time.time() + timeout
        _wait_ssh(cfg, saved, vm_dir,
                  lambda: _vm_alive(saved, vm_dir), deadline)
        return _running_result(name, saved, changed=False)

    os.makedirs(vm_dir, exist_ok=True)
    image = _resolve_image(cfg)
    disk = _ensure_disk(vm_dir, image)
    key, pub, keys_created = _ensure_keys(vm_dir, name)
    seed = _ensure_seed(vm_dir, name, user, pub, force=keys_created)

    port = _pick_port(saved)
    proc = _start_qemu(cfg, vm_dir, disk, seed, port)
    new_state = {
        "name": name,
        "pid": proc.pid,
        "host": "127.0.0.1",
        "port": port,
        "user": user,
        "key_path": key,
        "image_path": image,
    }
    _write_state(vm_dir, new_state)

    deadline = time.time() + timeout
    try:
        _wait_ssh(cfg, new_state, vm_dir, lambda: proc.poll() is None, deadline)
    except Exception:
        _stop(proc.pid, vm_dir)
        new_state["pid"] = 0
        _write_state(vm_dir, new_state)
        raise
    return _running_result(name, new_state, changed=True)


def _ensure_stopped(vm_dir, name):
    saved = _read_state(vm_dir)
    if saved and _vm_alive(saved, vm_dir):
        _stop(saved.get("pid") or 0, vm_dir)
        saved["pid"] = 0
        _write_state(vm_dir, saved)
        return {"name": name, "state": "stopped", "changed": True}
    if saved:
        saved["pid"] = 0
        _write_state(vm_dir, saved)
    return {"name": name, "state": "stopped", "changed": False}


def _ensure_absent(vm_dir, name):
    saved = _read_state(vm_dir)
    if saved and _vm_alive(saved, vm_dir):
        _stop(saved.get("pid") or 0, vm_dir)
    if os.path.isdir(vm_dir):
        shutil.rmtree(vm_dir)
        return {"name": name, "state": "absent", "changed": True}
    return {"name": name, "state": "absent", "changed": False}


def _qemu_vm_operator(cfg):
    if not isinstance(cfg, dict):
        raise RuntimeError("qemu_vm: config is %r, want an object" % (cfg,))
    name = cfg.get("name")
    if not name:
        raise RuntimeError("qemu_vm: :name is required")
    state = cfg.get("state") or "running"
    user = cfg.get("user") or "ent"
    vm_dir = os.path.join(_state_root(cfg), name)

    if state == "running":
        return _ensure_running(cfg, vm_dir, name, user)
    if state == "stopped":
        return _ensure_stopped(vm_dir, name)
    if state == "absent":
        return _ensure_absent(vm_dir, name)
    raise RuntimeError("qemu_vm: unknown :state %r" % (state,))


OPERATORS["qemu_vm"] = _qemu_vm_operator
