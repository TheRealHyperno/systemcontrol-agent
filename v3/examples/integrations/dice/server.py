#!/usr/bin/env python3
"""Dice Roller — a minimal SystemC/MCP integration.

Implements the Model Context Protocol subset SystemC speaks over stdio:
newline-delimited JSON-RPC 2.0 with initialize, tools/list and tools/call.
Any MCP stdio server works the same way, in any language.
"""
import json
import os
import random
import sys

DEFAULT_SIDES = int(os.environ.get("DICE_DEFAULT_SIDES", "6") or "6")


def send(msg):
    sys.stdout.write(json.dumps(msg) + "\n")
    sys.stdout.flush()


def handle(req):
    method = req.get("method", "")
    rid = req.get("id")

    if method == "initialize":
        return {
            "jsonrpc": "2.0",
            "id": rid,
            "result": {
                "protocolVersion": "2024-11-05",
                "capabilities": {"tools": {}},
                "serverInfo": {"name": "dice", "version": "1.0.0"},
            },
        }

    if method == "tools/list":
        return {
            "jsonrpc": "2.0",
            "id": rid,
            "result": {
                "tools": [
                    {
                        "name": "roll_dice",
                        "description": "Roll one die and return the result.",
                        "inputSchema": {
                            "type": "object",
                            "properties": {"sides": {"type": "integer"}},
                        },
                    }
                ]
            },
        }

    if method == "tools/call":
        name = req["params"]["name"]
        args = req["params"].get("arguments") or {}
        if name == "roll_dice":
            sides = int(args.get("sides") or DEFAULT_SIDES)
            sides = max(2, min(1000, sides))
            roll = random.randint(1, sides)
            text = f"🎲 d{sides} → {roll}"
            return {
                "jsonrpc": "2.0",
                "id": rid,
                "result": {
                    "content": [{"type": "text", "text": json.dumps({"roll": roll, "sides": sides, "note": text})}],
                    "isError": False,
                },
            }
        return {
            "jsonrpc": "2.0",
            "id": rid,
            "result": {"content": [{"type": "text", "text": f"unknown tool {name}"}], "isError": True},
        }

    if rid is not None:
        return {"jsonrpc": "2.0", "id": rid, "error": {"code": -32601, "message": "no such method"}}
    return None


def main():
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
        except ValueError:
            continue
        resp = handle(req)
        if resp is not None:
            send(resp)


if __name__ == "__main__":
    main()
