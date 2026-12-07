#!/usr/bin/env python3
"""Minimal CLIProxyAPI C-ABI and executor smoke test for a built plugin library."""

from __future__ import annotations

import base64
import ctypes
import json
import os
import pathlib
import stat
import sys
import tempfile


class Buffer(ctypes.Structure):
    _fields_ = [("ptr", ctypes.c_void_p), ("len", ctypes.c_size_t)]


Call = ctypes.CFUNCTYPE(
    ctypes.c_int,
    ctypes.c_char_p,
    ctypes.POINTER(ctypes.c_uint8),
    ctypes.c_size_t,
    ctypes.POINTER(Buffer),
)
Free = ctypes.CFUNCTYPE(None, ctypes.c_void_p, ctypes.c_size_t)
Shutdown = ctypes.CFUNCTYPE(None)


class PluginAPI(ctypes.Structure):
    _fields_ = [
        ("abi_version", ctypes.c_uint32),
        ("call", Call),
        ("free_buffer", Free),
        ("shutdown", Shutdown),
    ]


def main() -> int:
    if len(sys.argv) != 2:
        print(f"usage: {sys.argv[0]} /path/to/plugin.so", file=sys.stderr)
        return 2

    path = pathlib.Path(sys.argv[1]).resolve()
    with tempfile.TemporaryDirectory() as tmp:
        root = pathlib.Path(tmp)
        os.environ.update(HOME=tmp, USERPROFILE=tmp, XDG_CONFIG_HOME=tmp, APPDATA=tmp)
        lib = ctypes.CDLL(str(path))
        lib.cliproxy_plugin_init.argtypes = [ctypes.c_void_p, ctypes.POINTER(PluginAPI)]
        lib.cliproxy_plugin_init.restype = ctypes.c_int

        api = PluginAPI()
        rc = lib.cliproxy_plugin_init(None, ctypes.byref(api))
        if rc != 0 or api.abi_version != 1:
            raise RuntimeError(f"plugin init failed: rc={rc}, abi={api.abi_version}")

        def call(method: str, payload: dict) -> tuple[int, dict]:
            raw = json.dumps(payload).encode()
            array = (ctypes.c_uint8 * len(raw)).from_buffer_copy(raw) if raw else None
            out = Buffer()
            call_rc = api.call(method.encode(), array, len(raw), ctypes.byref(out))
            data = ctypes.string_at(out.ptr, out.len) if out.ptr else b""
            if out.ptr:
                api.free_buffer(out.ptr, out.len)
            return call_rc, json.loads(data)

        config = 'cookies: "test=cookie"\ndefault_model: "gemini-auto"\nallow_anonymous: true\n'.encode()
        rc, registration = call(
            "plugin.register",
            {
                "config_yaml": base64.b64encode(config).decode(),
                "schema_version": 6,
            },
        )
        if rc != 0 or not registration.get("ok"):
            raise RuntimeError(f"registration failed: {registration}")
        result = registration["result"]
        expected_version = os.environ.get("EXPECTED_PLUGIN_VERSION")
        if expected_version is not None:
            actual_version = result["metadata"]["Version"]
            if actual_version != expected_version:
                raise RuntimeError(
                    f"plugin version mismatch: expected {expected_version!r}, got {actual_version!r}"
                )
        assert result["capabilities"]["executor_model_scope"] == "oauth"
        fields = {f["Name"]: f for f in result["metadata"]["ConfigFields"]}
        if fields["reasoning_effort"]["Type"] != "enum" or fields["reasoning_effort"]["EnumValues"] != ["low", "medium", "high"]:
            raise RuntimeError(f"unexpected config field metadata: {fields}")

        if not result["capabilities"].get("model_router"):
            raise RuntimeError("model_router must be enabled")

        rc, model_response = call("model.register", {})
        if rc != 0 or not model_response.get("ok"):
            raise RuntimeError(f"model registration failed: {model_response}")
        model_ids = [m["ID"] for m in model_response["result"]["Models"]]
        if not any("gemini" in m for m in model_ids):
            raise RuntimeError(f"expected gemini models: {model_ids}")

        rc, auth_models = call("model.for_auth", {"Metadata": {"cookies": "test=cookie", "auth_user": ""}})
        if rc != 0 or not auth_models.get("ok"):
            err_code = (auth_models.get("error") or {}).get("code")
            if err_code != "gemini_web_model_discovery_failed":
                raise RuntimeError(f"model.for_auth failed: {auth_models}")

        rc, route = call("model.route", {"RequestedModel": "gemini-web/gemini-auto"})
        if (
            rc != 0
            or not route.get("ok")
            or not route["result"].get("Handled")
            or route["result"].get("TargetKind") != "self"
            or route["result"].get("TargetModel") != "gemini-auto"
        ):
            raise RuntimeError(f"model.route must handle gemini-web/gemini-auto with TargetKind=self: {route}")

        chat_request = {
            "model": "gemini-auto",
            "messages": [{"role": "user", "content": "hello"}],
            "reasoning_effort": "high",
        }
        rc, execution = call(
            "executor.execute",
            {
                "Model": "gemini-auto",
                "Payload": base64.b64encode(json.dumps(chat_request).encode()).decode(),
            },
        )
        if rc == 0 and execution.get("ok"):
            openai_payload = json.loads(base64.b64decode(execution["result"]["Payload"]))
            content = openai_payload["choices"][0]["message"]["content"]
            if not content:
                raise RuntimeError(f"empty assistant content: {openai_payload}")
        else:
            if execution.get("error"):
                error = execution["error"]
                if error["code"] not in ("gemini_web_init_failed", "model_unavailable", "gemini_error", "execution_failed"):
                    raise RuntimeError(f"unexpected error code: {error['code']}")

        bad_request = {"model": "gemini-auto", "messages": []}
        rc, execution = call(
            "executor.execute",
            {"Model": "gemini-auto", "Payload": base64.b64encode(json.dumps(bad_request).encode()).decode()},
        )
        if rc == 0 or execution["error"]["code"] != "request_scoped" or execution["error"]["http_status"] != 400:
            raise RuntimeError(f"expected request_scoped 400: {execution}")

        rc, management = call("management.register", {})
        mgmt_result = management.get("result") or {}
        routes = mgmt_result.get("routes") or mgmt_result.get("Routes") or []
        if rc != 0 or not any((r.get("Path") or r.get("path")) == "/v0/management/gemini-web/status" for r in routes):
            raise RuntimeError(f"expected /v0/management/gemini-web/status management route: {management}")

        rc, status = call("management.handle", {"Method": "GET", "Path": "/v0/management/gemini-web/status"})
        if rc != 0 or not status.get("ok") or status["result"]["StatusCode"] != 200:
            raise RuntimeError(f"status route failed: {status}")
        report = json.loads(base64.b64decode(status["result"]["Body"]))
        if report["provider"] != "gemini-web":
            raise RuntimeError(f"unexpected provider in status: {report}")

        api.shutdown()
    print(f"ABI smoke test passed: {result['metadata']['Name']} ({', '.join(model_ids)})")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())