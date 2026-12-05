"""Ent bootstrap program.

Sent by the Go client as the first protocol request (an `eval` request) and
executed in the server's global context by the minimal stub. It installs the
`exec` operator used by every later node request.

Keeping this as a separate program rather than part of the inline stub makes
the operator set easy to extend: add a function here and register it in
OPERATORS.
"""

import subprocess


def _exec_operator(command):
    # A string command is executed through shell semantics; a list command is
    # executed as an argument vector without a shell.
    if isinstance(command, str):
        args = command
        use_shell = True
    else:
        args = list(command)
        use_shell = False

    completed = subprocess.run(
        args,
        shell=use_shell,
        capture_output=True,
        text=True,
        errors="replace",
    )
    return {
        "stdout": completed.stdout,
        "stderr": completed.stderr,
        "status": completed.returncode,
    }


OPERATORS["exec"] = _exec_operator
