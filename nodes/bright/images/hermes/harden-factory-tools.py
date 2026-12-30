"""Remove controller-side reads/parsers from the sandboxed file-tool path."""

from pathlib import Path

path = Path("/opt/hermes-agent/tools/builtin/files/tool.py")
source = path.read_text(encoding="utf-8")
device_probe = "        if _is_blocked_device(path, base_dir=device_base):"
document_parser = "        extracted = _read_extracted_document(path, _resolved, offset, limit, task_id, tail=tail)"
assert source.count(device_probe) == source.count(document_parser) == 1, "Audit Hermes file tools after updating the pin"
source = source.replace(device_probe, """        from terminal_backends.workspace_paths import _terminal_env_type_for_task
        factory_sandbox = _terminal_env_type_for_task(task_id) == "aitown-sandbox"
        # On the controller, inspect sandbox path syntax only.
        if (is_blocked_device_path(path) if factory_sandbox else
                _is_blocked_device(path, base_dir=device_base)):""")
source = source.replace(document_parser, f"        extracted = None\n        if not factory_sandbox:\n    {document_parser}")
path.write_text(source, encoding="utf-8")
