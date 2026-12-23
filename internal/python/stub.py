"""Ent minimal remote server.

Reads one JSON object per line from stdin, dispatches it to an operator
registered in OPERATORS, and writes JSON responses and intermediate events to
stdout, one JSON object per line. Standard input is reserved for protocol
traffic and standard output carries nothing but JSONL; anything else the Python
runtime might otherwise print is not part of this protocol.

Besides the final response, an operation may emit request-scoped
``operation-start``/``operation-progress``/``operation-end`` events through the
ambient reporting API exposed to generated code as ``ent_runtime``. Each event
carries its own template and named values. An operation that does not report an
explicit end still gets an automatic ``operation-end`` on return or exception so
the stream is always closed.

The program is dependency-free and written for Python 3. It is passed to the
remote interpreter through `python3 -c`, so it must be self-contained.
"""

import contextvars
import json
import sys
import traceback
import types

# Operator registry. The `eval` operator below lets the client install further
# operators (notably the pygen-compiled `exec` operator) at run time.
OPERATORS = {}


def _error_payload(exc):
    return {
        "type": type(exc).__name__,
        "message": str(exc),
        "traceback": traceback.format_exc(),
    }


def _eval_operator(source):
    # Execute interpreter source as statements in this module's global context
    # so it can install further operators.
    exec(compile(source, "<ent-eval>", "exec"), globals())


# ---------------------------------------------------------------------------
# Ambient request-local reporting.

# _REPORT holds the active request's reporting state. It is a ContextVar so a
# future asynchronous dispatcher cannot leak state between requests, even though
# the first milestone dispatches synchronously.
_REPORT = contextvars.ContextVar("ent_report", default=None)


class _ReportState(object):
    __slots__ = ("request_id", "ended")

    def __init__(self, request_id):
        self.request_id = request_id
        self.ended = False


def _write_line(payload):
    # A serialization failure is a request failure, not a silently ignored
    # presentation error, so it is allowed to propagate.
    sys.stdout.write(json.dumps(payload, separators=(",", ":")) + "\n")
    sys.stdout.flush()


def _emit_event(kind, template, values, status=None, error=None):
    state = _REPORT.get()
    if state is None:
        raise RuntimeError("ent.report used outside an active operation")
    if state.ended:
        raise RuntimeError("ent.report used after the operation already ended")
    if not isinstance(template, str):
        raise TypeError("ent.report template must be a string")
    if values is None:
        values = {}
    if not isinstance(values, dict):
        raise TypeError("ent.report values must be a dict")
    event = {
        "event": kind,
        "version": 1,
        "request_id": state.request_id,
        "template": template,
        "values": values,
    }
    if status is not None:
        event["status"] = status
    if error is not None:
        event["error"] = error
    if kind == "operation-end":
        state.ended = True
    _write_line(event)


def report_start(template, values=None):
    """Emit an operation-start event with the caller's template and values."""
    _emit_event("operation-start", template, values)


def report_progress(template, values=None):
    """Emit an operation-progress event with the caller's template and values."""
    _emit_event("operation-progress", template, values)


def report_end(template, values=None):
    """Emit an explicit operation-end event.

    After this call further reporting for the request fails; the stub's
    automatic end is suppressed when an explicit end was emitted.
    """
    _emit_event("operation-end", template, values)


def _automatic_end(state, status, error=None):
    if state is None or state.ended:
        return
    event = {
        "event": "operation-end",
        "version": 1,
        "request_id": state.request_id,
        "status": status,
    }
    if error is not None:
        event["error"] = error
    state.ended = True
    _write_line(event)


# A synthetic module lets the linked `ent.report` Python functions import the
# ambient primitives without the transpiler needing to know about reporting.
def _install_runtime_module():
    mod = types.ModuleType("ent_runtime")
    mod.report_start = report_start
    mod.report_progress = report_progress
    mod.report_end = report_end
    sys.modules["ent_runtime"] = mod


_install_runtime_module()


def _dispatch(form):
    name = form[0]
    operator = OPERATORS.get(name)
    if operator is None:
        raise NameError("unknown operator: %r" % (name,))
    return operator(*form[1:])


def _handle_line(raw):
    try:
        request = json.loads(raw)
    except Exception:
        # Malformed input cannot be associated with a request ID.
        return None
    if not isinstance(request, dict):
        return None

    response = {"request_id": request.get("request_id")}
    if "node" in request:
        response["node"] = request["node"]

    token = _REPORT.set(_ReportState(request.get("request_id")))
    try:
        result = _dispatch(request["request"])
    except Exception as exc:
        _automatic_end(_REPORT.get(), "failed", _error_payload(exc))
        response["error"] = _error_payload(exc)
    else:
        _automatic_end(_REPORT.get(), "ok")
        if result is not None:
            response["result"] = result
    finally:
        _REPORT.reset(token)
    return response


OPERATORS["eval"] = _eval_operator


def _main():
    for raw in sys.stdin:
        raw = raw.strip()
        if not raw:
            continue
        response = _handle_line(raw)
        if response is None:
            # The channel can no longer be trusted: close it immediately.
            return 1
        sys.stdout.write(json.dumps(response, separators=(",", ":")) + "\n")
        sys.stdout.flush()
    return 0


sys.exit(_main())
