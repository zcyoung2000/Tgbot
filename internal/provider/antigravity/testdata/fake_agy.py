#!/usr/bin/env python3
import json
import sys

selected_model = "default-model"

def model_option():
    return {
        "type": "select",
        "id": "model",
        "name": "Model",
        "category": "model",
        "currentValue": selected_model,
        "options": [
            {"name": "Default", "value": "default-model"},
            {"name": "Gemini Carbon", "value": "gemini-4-carbon"},
        ],
    }


def send(value):
    sys.stdout.write(json.dumps(value) + "\n")
    sys.stdout.flush()


for line in sys.stdin:
    request = json.loads(line)
    method = request.get("method")
    request_id = request.get("id")
    if method == "initialize":
        send({
            "jsonrpc": "2.0",
            "id": request_id,
            "result": {
                "protocolVersion": 1,
                "agentCapabilities": {
                    "sessionCapabilities": {
                        "resume": {},
                        "systemPrompt": {},
                    }
                },
                "authMethods": [],
            },
        })
    elif method == "session/resume":
        send({
            "jsonrpc": "2.0",
            "id": request_id,
            "error": {"code": -32001, "message": "session expired"},
        })
    elif method == "session/new":
        send({"jsonrpc": "2.0", "id": request_id, "result": {"sessionId": "fresh-session", "configOptions": [model_option()]}})
    elif method == "session/set_config_option":
        selected_model = request["params"]["value"]
        send({"jsonrpc": "2.0", "id": request_id, "result": {"configOptions": [model_option()]}})
    elif method == "session/prompt":
        session_id = request["params"]["sessionId"]
        send({
            "jsonrpc": "2.0",
            "method": "session/update",
            "params": {
                "sessionId": session_id,
                "update": {
                    "sessionUpdate": "agent_message_chunk",
                    "content": {"type": "text", "text": "ACP recovered with history"},
                },
            },
        })
        send({
            "jsonrpc": "2.0",
            "id": request_id,
            "result": {
                "stopReason": "end_turn",
                "usage": {"inputTokens": 31, "outputTokens": 7, "totalTokens": 38},
            },
        })
