# V2 removal map

Historical record. The nodes are now named `bright` (formerly "Hub") and `handover` (formerly "Spoke" or "products
node"); paths that still exist are listed under their current names.

| Path | Disposition | Reason |
| --- | --- | --- |
| `factory/plugin`, `factory/tests`, `factory/evals`, `factory/scripts`, `factory/sandbox` | Remove | V1 governance, installer and Python broker adapter. Retain the Hermes gateway configuration and broker-native integration checks. The Python manifest and lock served the removed tooling. |
| `factory/config`, `factory/profiles` | Keep | Inputs for the forthcoming rewrite. Their V1 references are inactive. |
| `spoke`, `templates/pipelines/woodpecker`, Ansible `k3s` and `spoke_ops` | Remove | GitHub replaces the forge and CI. The products VPS no longer runs Kubernetes. |
| `templates/pipelines/github/container-delivery.yml` | Remove | It signed project images keyless and opened GitOps PRs. `project-kit` delivery and central signing replace it. |
| `templates/pipelines/github/{ci,security}.yml` | Remove | `project-kit/workflows` replaces them; nothing in the repository used them. |
| `hub/komodo`, Compose Komodo and Mongo, and their configuration and backup hooks | Remove | Products are deployed by our own deployer (`nodes/handover/deployer`). Hub restic backups remain. |
| `internal/housekeeper`, Housekeeper systemd, scripts and secrets | Remove | The replacement is outside this cleanup. |
| `internal/setup`, `internal/security`, CLI consumers and orphan packages | Remove | Drop the wizard and V1 audit command. Keep host bootstrap, image verification, broker and gateway controls, targeted CI checks, and external scanners. The legacy SSH confirmation command is removed. Ansible preserves an already-closed port and requires an active Tailnet address before closing it. |
| `internal/credgateway` | Keep | Retain LLM, Telegram, VictoriaMetrics, Firecrawl provenance and generic transport validation. Remove forge imports, CI activation and Kubernetes observation. |
| `internal/provision`, `internal/secrets`, `internal/readiness`, `cmd/aitown` | Keep | Retain Hub provisioning, SSH, SOPS and service health. Drop legacy deployment and setup branches. |
| `internal/factorycli`, `internal/agents`, `internal/tunnel`, `internal/provider` | Remove | No remaining command loads the old plugin, capability catalog, K3s tunnel or wizard discovery. Terraform retains provider integration. |
| `hub`, `terraform`, retained Ansible roles, GitHub templates and Renovate | Keep | Factory infrastructure, sandboxing, secrets, metrics and CI. |
| `docs/en`, `docs/pt-BR` | Keep and update | Preserve paired ADR history, retire V1-only guides, and update live operator guidance. |

`go list` showed that the old setup and audit packages were CLI dependencies. The gateway and broker executables load their runtime policies independently. The path audit also covered Compose, provisioning, backup, secrets, CI and integration tests, where deleted components had indirect consumers.

The Compose boundary test covers internal networks, socket isolation, digest references and the runsc requirement. The gateway retains escaped-secret redaction, upstream TLS and Firecrawl provenance, with focused regression tests. The broker still rejects deprecated factory credentials in worker environments. Existing v3 workstation configs can still be read with retired sections present. VictoriaMetrics consumes Hub metrics on loopback using the previously locked image.

## Additional removals and restored skills

| Path | Disposition | Reason |
| --- | --- | --- |
| `skills/aitown-{bootstrap,secrets,hub-ops}` | Keep | Current operator procedures for Hub provisioning, SOPS, metrics and backups. |
| `skills/embed.go` | Remove | The retired capability manifest and skill installer were its consumers. The skills remain readable in the repository. |
| `skills/aitown-{factory,housekeeper,security-audit,spoke-ops}`, `skills/housekeeper/` | Remove | The V1 plugin, operator agent, audit CLI and product cluster those skills operated were retired. |
| `internal/githubintegration` | Remove | The workstation setup flow and Forgejo importer consumed the App registration client. The gateway retains runtime App authentication and key validation. |
| `internal/repoharden` | Remove | Its GitHub and Forgejo branch-protection commands belonged to the V1 setup flow. GitHub rulesets still need to be configured explicitly for V2 repositories. |
| CLI `deployment.go`, `gitops_publish.go`, `release_{drill,next}.go`; Make `setup-spoke-plan`, `setup-spoke`, `e2e-spoke` | Remove | These converged, published, verified or drilled the removed K3s delivery path. The generic GitHub release and Hub image workflows remain. |
| Make `factory-test`, `factory-eval`, `factory-eval-live`, `factory-lock-check`, `plugins-pin`, `security-static`, `lockdown-ssh`, `smoke` | Remove | Their V1 entry points were retired. Go and container checks, host firewall rules and functional Hub health checks remain. |

## GitHub App

`internal/credgateway/githubapp.go` retains the mandatory repository denylist and obtains short-lived installation tokens for one repository ID. It checks live GitHub installation membership before returning even a cached token. The worker scope requests Contents write, Pull requests write and Issues read, with implicit Metadata read. Install the App on selected product repositories only, with no Workflows or Administration permissions. [GitHub installation access token documentation](https://docs.github.com/en/rest/apps/apps#create-an-installation-access-token-for-an-app).

The component has no public route or credential configuration yet. The next step is to load the App key and IDs into the gateway-only SOPS profile, initialize the App with the gateway's public-only GitHub client, and authorize an authenticated broker task for one assigned repository before using the token. Keep keys and tokens out of Hermes, status responses and logs. Use repository rules and a separate deploy identity to gate protected branches and production.

| Original gateway test | Retained coverage or reason for removal |
| --- | --- |
| `TestMigrationMintsRepositoryScopedReadOnlyToken`, `TestMigrationDeniesInfrastructureRepositories`, `TestMigrationGitSuffixCaseCannotBypassRepositoryPolicy` | Ported to exact worker scope, mandatory denylist and malformed repository-name checks. The clone URL parser was specific to Forgejo import. |
| `TestGitHubAppClientUsesSSRFCheckedDialerEvenOnTailnetRoutes` | Retains public-origin success and rejection of private, metadata and Tailnet resolutions. The Forgejo Tailnet route no longer exists. |
| `TestMigrationStaticRedactionCoversTheAppKey`, `TestMigrationHasNoPersonalAccessTokenFallback` | The shared redaction and App error tests cover key scrubbing. Direct App tests cover absence of PAT fallback. Forgejo response and request assertions no longer apply. |
| `TestMigrationRouteVendsNoTokensToCallers`, `TestDynamicAuthorizationUnauthorizedCallersCannotNameTheRepositoryID` | Exercised the removed Forgejo import HTTP request surface. Recreate route-level tests when the authenticated V2 broker route is wired. Component tests verify the exact GitHub request scopes. |
| `TestDynamicAuthorizationDenialDropsTheCachedStatus` | Exercised the removed import catalog cache. Repository denial still invalidates the token cache. |
| `TestCancelledCallerDoesNotPoisonOtherImportsOrCatalog` | Preserves the independent-caller and outage-backoff assertions. The catalog cache assertion was specific to the removed integration UI. |

## Removed secrets and provisioning tests

Compared all named tests against HEAD. The initial cleanup reduced secrets from 47 to 12 tests and provisioning from 44 to 37. The metrics credential boundary is back in the secrets suite. The still-relevant App key validations are covered by the restored gateway tests.

| Package and reason | Original test names |
| --- | --- |
| Secrets · retired Spoke alerting | `TestAlertmanagerRulesHaveStructuredAnnotations`, `TestAlertmanagerTelegramTemplateRendering`, `TestSpokeAlertmanagerExampleTemplateAndInhibit` |
| Secrets · the wizard's R2/S3 input resolver was removed. Restic still accepts its explicit SOPS profile. | `TestResolveBackupStorageCloudflareR2`, `TestResolveBackupStorageRejectsInvalidInputs`, `TestResolveBackupStorageS3Compatible` |
| Secrets · retired Forgejo bootstrap | `TestBootstrapForgejoEndToEndMockAPI`, `TestBootstrapForgejoRealSops`, `TestReconcileForgejoImportRejectsRenovateBotAdmin`, `TestReconcileForgejoImportTokenScopeReconciliation`, `TestWaitForForgejoReadyAuthAndDiagnostics` |
| Secrets · retired Housekeeper credentials | `TestBootstrapHousekeeperOpsRealSops`, `TestBootstrapHousekeeperOpsRejectsBadSpokeOutput`, `TestHousekeeperSpokeOpsProfileIsOptionalAndRootOnlyPath` |
| Secrets · retired Forgejo import bootstrap and its legacy configuration. Live GitHub membership and absence of PAT fallback are now tested in the gateway. | `TestBootstrapImportRealSops`, `TestBootstrapImportRejectsBadInputBeforeAnyIO`, `TestImportGroupHasFiveKeysAndNoRepositoryList`, `TestLegacyRepositoryAllowlistIsRejected`, `TestObsoleteGitHubTokenIsRejected`, `TestPrivateImportCredentialBoundary` |
| Secrets · the removed workstation PEM encoder is superseded by gateway key validation. PKCS#1/PKCS#8, malformed and weak keys, and the size boundary are covered there. | `TestParseGitHubAppPrivateKey` |
| Secrets · retired init wizard and its CI log parser. The provisioner still verifies digests and provenance against the registry, with separate existing tests. | `TestFetchHubImageDigestsParsingAndValidation`, `TestRunInitWizardRealSopsEndToEnd`, `TestRunInitWizardRequiresTTY` |
| Secrets · retired cluster observer and vmauth provisioning. The remaining metrics-only confidentiality assertions are restored. | `TestBootstrapObserverRealSops`, `TestEnsureVMReader`, `TestHermesGatewayEnvKeepsObserverSecretsInTheGateway` |
| Secrets · removed batch preparation and its mixed Hub/Spoke profile reconciliation. Single-file encrypt, decrypt and apply still have coverage. | `TestMissingProfilesAndFlags`, `TestPrepareProfilesFailClosedAndNoOverwrite`, `TestPrepareProfilesRealSopsRoundTrip`, `TestPrepareProfilesSharedMonitoringTokenAndResume`, `TestPrepareProfilesValidationAndRedaction` |
| Secrets · retired Kubernetes manifest batching and Argo CD secret example | `TestApplyBatchesMultipleSpokeProfilesIntoSingleSSHCall`, `TestArgoCDRepoExampleIsAnHTTPSRepositorySecret` |
| Secrets · retired Woodpecker activation credentials | `TestHermesGatewayEnvWoodpeckerActivate` |
| Provision · retired Spoke GitOps rendering and publication, including private product manifests and the cloudflared opt-in | `TestPublishSpokeGitOpsBareRemoteRoundTrip`, `TestPublishSpokeGitOpsCloudflaredIsOptInAndSticky`, `TestPublishSpokeGitOpsPreservesPrivateProducts`, `TestPublishSpokeGitOpsValidationAndDryRun`, `TestRenderRealSpokeTree`, `TestRenderSpokeGitOps` |
| Provision · retired cluster policy seeding | `TestApplySetupSpokeSeedsPoliciesOnceThenAppliesRootLast` |

## Node names

The CLI still reads a workstation config with the former keys (`hub`, `products`, `spoke` and their VPS ids), and the
former `HUB_TAILNET_IP`, `PRODUCTS_TAILNET_IP` and `SPOKE_TAILNET_IP` env keys are still honored when rendering the
Headscale config. Terraform keeps `hub_*`/`spoke_*` as deprecated variables and uses `moved` blocks, so no resource is
recreated.
