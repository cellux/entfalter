"""Ent minimal remote server.

Reads one JSON object per line from stdin, dispatches it to an operator
registered in OPERATORS, and writes exactly one JSON response per line to
stdout. Standard input is reserved for protocol traffic and standard output
carries nothing but JSONL; anything else the Python runtime might otherwise
print is not part of this protocol.

The program is dependency-free and written for Python 3. It is passed to the
remote interpreter through `python3 -c`, so it must be self-contained.
"""

import json
import sys
import traceback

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

    try:
        result = _dispatch(request["request"])
    except Exception as exc:
        response["error"] = _error_payload(exc)
    else:
        if result is not None:
            response["result"] = result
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
