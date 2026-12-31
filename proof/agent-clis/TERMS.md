# The terms of the four vendors

The pages below were read on **2026-12-31**. The proof quotes them; it does
not draw a conclusion about legality beyond what they say. The owner decides.

## Claude Code — Anthropic

[Legal and compliance](https://code.claude.com/docs/en/legal-and-compliance)
(read 2026-12-31):

> Unless we've mutually agreed otherwise, preinstalling or running Claude Code
> in your products or services (e.g. in hosted sandboxes or other agent
> infrastructure) requires agreeing to our Commercial Terms of Service and
> complying with the conditions below: Customers may not pay for, resell, or
> intermediate Claude usage on their end users' behalf. Each end user must
> authenticate with their own Anthropic API key, Claude subscription plan
> credentials, or 3P inference provider credential (Amazon Bedrock, Google
> Cloud's Agent Platform, Microsoft Foundry).

> OAuth authentication is intended exclusively for purchasers of Claude Free,
> Pro, Max, Ultra, Team, and Enterprise subscription plans and is designed to
> support ordinary use of Claude Code and other native Anthropic applications.

> Anthropic does not permit third-party developers to offer Claude.ai login
> into their own applications, or to route requests through Free, Pro, Max, or
> Ultra plan credentials on behalf of their users. Moreover, developers may not
> collect, store, or intermediate Claude.ai credentials or session tokens —
> sign-in to a Claude account must complete through Anthropic's own flow.

> Nor does this prevent an end user from signing in to the unmodified Claude
> Code binary with their own Claude subscription, including where a platform
> hosts Claude Code as described under Can customers offer Claude Code in their
> products? above.

[Consumer Terms of Service](https://www.anthropic.com/legal/consumer-terms)
(effective 8 October 2025, read 2026-12-31) governs the account of the owner
when it is a personal plan.

## Codex — OpenAI

### Running Codex without a terminal

[Non-interactive mode](https://learn.chatgpt.com/docs/non-interactive-mode)
(read 2026-12-31) is the page of OpenAI about `codex exec`, the way to run
Codex from a script:

> `codex exec` reuses saved CLI authentication by default.

And, on the case the factory cares about, a ChatGPT plan used from a script:

> **Use ChatGPT-managed auth in CI/CD (advanced)** — Read this if you need to
> run CI/CD jobs with a Codex user account instead of an API key, such as
> enterprise teams using ChatGPT-managed Codex access on trusted runners or
> users who need ChatGPT/Codex rate limits instead of API key usage. API keys
> are the right default for automation because they are simpler to provision
> and rotate. Use this path only if you specifically need to run as your Codex
> account.

> Treat `~/.codex/auth.json` like a password: it contains access tokens. Don't
> commit it, paste it into tickets, or share it in chat.

> Do not use this workflow for public or open-source repositories.

The device-code sign-in, which is what `login.sh codex` uses, is described in
[Authentication](https://learn.chatgpt.com/docs/auth) (read 2026-12-31):

> Enable device code login in your ChatGPT security settings (personal account)
> or ChatGPT workspace permissions (workspace admin).

The account of the owner is governed by the
[Terms of Use](https://openai.com/policies/terms-of-use/) (published and
effective 1 January 2026, read 2026-12-31):

> Registration. You must provide accurate and complete information to register
> for an account to use our Services. You may not share your account
> credentials or make your account available to anyone else and are
> responsible for all activities that occur under your account.

> Interfere with or disrupt our Services, including circumvent any rate limits
> or restrictions or bypass any protective measures or safety mitigations we
> put on our Services.

The [Usage Policies](https://openai.com/policies/usage-policies/) (read
2026-12-31) apply to every use of the services.

## omp — Stencil Labs

[Terms of Service](https://stencil.so/legal/terms) (effective 17 September
2026, read 2026-12-31):

> 2.3. Account. You must provide accurate, complete information and keep it
> current. You are responsible for all activity under your account and for
> keeping credentials confidential.

> 2.4. Multiple Accounts. You may not create or use accounts in bulk, or use
> multiple accounts to circumvent usage limits, billing, promotions,
> suspensions, or any other restriction.

> 5. (f) probe, scan, penetrate, or circumvent security or rate-limiting
> measures, or place an unreasonable load on the Services' infrastructure;

## agy — Google Antigravity

[Google Antigravity Additional Terms of Service](https://antigravity.google/terms)
(read 2026-12-31). The clause that matters for the factory is the sixth one:

> 6. Do not abuse, harm, interfere with, or disrupt the Service. This includes,
> but is not limited to: (a) using entitlements or credentials (such as OAuth
> tokens) provided by the Antigravity service directly within third-party
> software, tools, or services outside the official Antigravity runtime; (b)
> modifying or bypassing the Antigravity runtime, or repurposing the
> Antigravity harness to act as a raw model proxy for an external agent loop
> or inference backend; or (c) sharing, pooling, or reselling individual
> entitlements across multiple users. However, running the unmodified
> Antigravity harness through its supported interfaces—such as wrapping it
> with a third-party user interface (e.g., via agent client protocol), calling
> it as a tool or subagent from another harness, using the Antigravity CLI in
> headless mode, or configuring it through supported customization and
> extension mechanisms (such as custom agents, MCP servers, skills, rules,
> hooks, plugins, or supported prompt extensions)—is permitted. Violations may
> result in **suspension of your Antigravity access with an appeal path for
> re-enablement. This will have no impact on your broader Google account.**

The [Google Terms of Service](https://policies.google.com/terms) (effective
30 July 2026, read 2026-12-31) and the
[Gemini API Additional Terms of Service](https://ai.google.dev/gemini-api/terms)
(read 2026-12-31) apply to the account of the owner.

## What the factory does with these words

- The **login stays in the volume of its own CLI** and is never read, printed
  or copied by the driver. That answers the clause about "using entitlements
  or credentials directly within third-party software": the proof never takes
  the token out of the CLI.
- The **CLI is not modified** and is called through its own interface: the
  stream of Claude Code, the app server of Codex, the ACP of omp and of agy.
- The factory **does not ask the vendor for a key of its own**: a real run
  sets no gateway variable, so the CLI uses the subscription of the owner.
- The **quota of the owner is the quota of the CLI**: the factory does not
  share an account between users, and it does not remove the rate limits.
- What the proof cannot answer is whether a given use of a subscription is
  accepted by the vendor. The pages above are the source; the owner decides.
