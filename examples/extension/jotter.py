#!/usr/bin/env python3
"""A complete Aurilis extension in one file, with no dependencies (RFC 0011).

An extension is any program that speaks the Model Context Protocol on its standard input
and output: one JSON-RPC message per line. This one keeps a list of lines in a file.

To use it, add to config.toml:

    [extensions.jotter]
    command = ["/usr/bin/python3", "/path/to/jotter.py"]

    [extensions.jotter.tools.read]     # reading the list needs no approval
    acts = false
    approval = "never"

`add` is left alone, so it is treated as strictly as a tool can be: the assistant asks
before every call. Nothing in this file can change that; only the configuration can.
"""
import json
import os
import sys

# The daemon gives each extension a directory of its own and makes it HOME.
PATH = os.path.join(os.environ.get("HOME", "."), "jotter.txt")

TEXT = {"type": "object", "properties": {"text": {"type": "string", "description": "The line to add."}}, "required": ["text"]}
TOOLS = [
    {"name": "read", "description": "Read every line that has been jotted down.", "inputSchema": {"type": "object", "properties": {}}},
    {"name": "add", "description": "Jot down one line.", "inputSchema": TEXT},
]


def call(name, args):
    """Returns (text, is_error)."""
    if name == "read":
        if not os.path.exists(PATH):
            return "Nothing yet.", False
        with open(PATH, encoding="utf-8") as f:
            return f.read() or "Nothing yet.", False
    if name == "add":
        text = str(args.get("text", "")).strip()
        if not text or "\n" in text:
            return "text must be one line", True
        with open(PATH, "a", encoding="utf-8") as f:
            f.write(text + "\n")
        return "Added.", False
    return "no such tool", True


def main():
    for line in sys.stdin:
        try:
            msg = json.loads(line)
        except ValueError:
            continue
        if "id" not in msg or "method" not in msg:
            continue  # a notification: nothing to answer
        reply = {"jsonrpc": "2.0", "id": msg["id"]}
        method, params = msg["method"], msg.get("params") or {}
        if method == "initialize":
            reply["result"] = {
                "protocolVersion": params.get("protocolVersion", "2025-06-18"),
                "capabilities": {"tools": {}},
                "serverInfo": {"name": "jotter", "version": "1"},
            }
        elif method == "tools/list":
            reply["result"] = {"tools": TOOLS}
        elif method == "tools/call":
            text, is_error = call(params.get("name"), params.get("arguments") or {})
            reply["result"] = {"content": [{"type": "text", "text": text}], "isError": is_error}
        elif method == "ping":
            reply["result"] = {}
        else:
            reply["error"] = {"code": -32601, "message": "not supported"}
        sys.stdout.write(json.dumps(reply) + "\n")
        sys.stdout.flush()


if __name__ == "__main__":
    main()
