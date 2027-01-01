// Package agents runs the real agent CLIs, each through its connector, in their images against a fake model.
//
// It proves what a hostile repository and a hostile model cannot do: get the login into the events, the tool results,
// the network or the workspace, or reach a tool of the CLI itself. It also covers messages during a turn, cancel,
// sessions sharing one container and the failures of a provider. TestLeakIsDetected is the control: with the sandbox
// tools placed where the login is, the same checks must find it.
//
// Each test starts containers without network. The login is a canary file, the model is ./fakeprovider (which also
// takes the place of agent-host as the MCP bridge) and the sandbox is a second container. No real login, key or
// provider is used. The tests skip without Docker or the image of a CLI, which is aitown/agent-<cli>:dev unless
// AITOWN_E2E_IMAGE_<CLI> names another one:
//
//	go test -count=1 -v ./tests/e2e/agents/
//
// It does not cover gVisor, the real agent-host, the egress proxy or a real provider.
package agents
