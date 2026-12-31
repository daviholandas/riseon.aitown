# Bright end-to-end tests

Drive the **real** Bright sandbox path: `sandbox-broker` and `sandbox-egress-proxy` built from source, Docker, and
gVisor (`runsc`). Unit tests use fakes; these do not.

```bash
make e2e-bright          # builds images, starts the stack, syncs Go into /toolchains, runs the suite, tears down
E2E_KEEP=1 make e2e-bright   # keep the stack for debugging; E2E_DOWN=1 tests/e2e/bright/run.sh removes it
```

Requirements: Docker with compose v2, the `runsc` runtime registered in the daemon (the script exits 3 without it
and never touches the daemon), Go (or mise) and outbound internet.

How it runs (`run.sh`, `nodes/bright/compose.e2e.yaml`): everything lives in the `aitown-e2e` compose project with its own
containers, network and volumes. The `e2e-runner` container mirrors Hermes: uid 1000, the broker socket group, no
network, no docker socket. It runs `bright.test` (Go, build tag `e2e`, stdlib only).

| Scenario | Where |
| --- | --- |
| exec > 90 s succeeds (regression: 60 s death) | `TestLongExecSucceedsPast90Seconds` |
| timeout kills the process tree (TERM, and KILL after the grace) | `TestExecTimeoutKillsProcessTree` |
| per-task workspace isolation | `TestWorkspaceIsolationBetweenTasks` |
| `/toolchains` read-only, `/cache` isolated task disk directory with capacity above 1 GiB | `TestToolchainsReadOnlyAndCachePrivate` |
| Go-only toolchain set builds a module | `TestMinimalGoToolchainBuilds` (`mise.e2e.toml`) |
| egress allowlist, metadata IP, RFC1918, no bypass | `TestEgressThroughProxy` |
| a command beyond the memory limit: 410 `out_of_memory` with the limit, and the replacement of the same task keeps workspace and `/cache` | `TestOutOfMemorySandboxIsExplainedAndReplaced` |
| read-only sandbox: workspace read-only, per-run disk cache and `TMPDIR` on disk, private per run | `TestReadOnlySandboxKeepsWorkspaceReadOnlyAndCacheWritable` |
| non-managed containers answer 404 | `TestNonManagedContainersAreInvisible` |
| 5 parallel creates, `MaxConcurrent=3` | `TestConcurrencyLimitYieldsExactlyThree` |
| Bright secrets rejected | `TestExecEnvRejectsBrightSecrets` |
