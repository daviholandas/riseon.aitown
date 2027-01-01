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

# These deployment flags must not be replaced by a persistent Hermes .env.
path = Path("/opt/hermes-agent/hermes_constants.py")
source = path.read_text(encoding="utf-8")
anchor = '"HERMES_INSTALL_STATE_DIR", "HERMES_POOL_CLAIM_SECRET"})'
assert source.count(anchor) == 1, "Audit Hermes launch-only environment after updating the pin"
source = source.replace(anchor, '"HERMES_INSTALL_STATE_DIR", "HERMES_POOL_CLAIM_SECRET", "AITOWN_AGENTS_ENABLED", "AITOWN_COORDINATOR_ENABLED", "AITOWN_DISPATCH_RUNNER"})')
path.write_text(source, encoding="utf-8")

# Bundled model providers are discovered independently of plugins.disabled.
path = Path("/opt/hermes-agent/providers/__init__.py")
source = path.read_text(encoding="utf-8")
anchor = '    if source != "bundled" and _plugin_disabled(plugin_dir):'
assert source.count(anchor) == 1, "Audit Hermes model providers after updating the pin"
source = source.replace(anchor, '''    if os.environ.get("AITOWN_AGENTS_ENABLED") == "1" and plugin_dir.name == "claude-subscription-directsdk-experimental":
        return False
''' + anchor)
path.write_text(source, encoding="utf-8")

# The built-in Anthropic provider can otherwise borrow a Claude Code login.
path = Path("/opt/hermes-agent/agent/credential_sources.py")
source = path.read_text(encoding="utf-8")
anchor = '    return adopt_external_logins_enabled() and not cli_login_served_by("claude_code")'
assert source.count(anchor) == 1, "Audit Hermes credential sources after updating the pin"
source = source.replace(anchor, '    if os.environ.get("AITOWN_AGENTS_ENABLED") == "1":\n        return False\n' + anchor)
path.write_text(source, encoding="utf-8")

# Do not resolve Anthropic login tokens from a persistent Hermes .env.
path = Path("/opt/hermes-agent/agent/anthropic_credentials.py")
source = path.read_text(encoding="utf-8")
anchor = '    token = _first_env("ANTHROPIC_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN")'
assert source.count(anchor) == 1, "Audit Hermes Anthropic token resolution after updating the pin"
source = source.replace(anchor, '    if os.environ.get("AITOWN_AGENTS_ENABLED") == "1":\n        return None\n' + anchor)
path.write_text(source, encoding="utf-8")

# Do not lease or refresh Anthropic credentials stored by an older Hermes.
path = Path("/opt/hermes-agent/agent/credential_pool/pool.py")
source = path.read_text(encoding="utf-8")
anchor = "        if entry.auth_type != AUTH_TYPE_OAUTH or not entry.refresh_token or claude_code_row_off(self.provider, entry):"
assert source.count(anchor) == 1, "Audit Hermes credential refresh after updating the pin"
source = source.replace(anchor, '        if os.environ.get("AITOWN_AGENTS_ENABLED") == "1" and self.provider == "anthropic":\n            return None\n' + anchor)
anchor = "            if (entry.auth_type == AUTH_TYPE_API_KEY and not entry.runtime_api_key) or claude_code_row_off(self.provider, entry):"
assert source.count(anchor) == 1, "Audit Hermes credential selection after updating the pin"
source = source.replace(anchor, '            if os.environ.get("AITOWN_AGENTS_ENABLED") == "1" and self.provider == "anthropic":\n                continue\n' + anchor)
path.write_text(source, encoding="utf-8")

# Do not resolve the native Anthropic provider through a persistent dotenv file.
path = Path("/opt/hermes-agent/hermes_cli/auth.py")
source = path.read_text(encoding="utf-8")
anchor = '    """Resolve API key and base URL for an API-key provider."""\n    pconfig = _registry_lookup(provider_id)'
assert source.count(anchor) == 1, "Audit Hermes provider credentials after updating the pin"
source = source.replace(anchor, '    """Resolve API key and base URL for an API-key provider."""\n    if os.environ.get("AITOWN_AGENTS_ENABLED") == "1" and provider_id == "anthropic":\n        raise AuthError("Anthropic is reserved for the agent runtime", provider=provider_id, code="invalid_provider")\n    pconfig = _registry_lookup(provider_id)')
path.write_text(source, encoding="utf-8")

# Hermes limits model iterations, but one response can request many tools. In the
# interactive coordinator, let each iteration execute at most one tool call.
path = Path("/opt/hermes-agent/agent/turn_tool_round.py")
source = path.read_text(encoding="utf-8")
anchor = "    assistant_message.tool_calls = agent._deduplicate_tool_calls(agent._cap_delegate_task_calls(emitted))"
assert source.count(anchor) == 1, "Audit Hermes tool rounds after updating the pin"
source = source.replace(anchor, anchor + "\n    if __import__('os').environ.get('AITOWN_COORDINATOR_ENABLED') == '1':\n        assistant_message.tool_calls = assistant_message.tool_calls[:1]")
path.write_text(source, encoding="utf-8")
