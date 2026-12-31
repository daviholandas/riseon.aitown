# Sign-in, one CLI at a time

The sign-in is done by the owner, by hand, inside the container of the CLI.
Nothing of the credential passes through a chat, a log, an image or a file of
this repository.

The rules are the same for every CLI:

1. The container is started with an empty home that the factory creates. No
   login of one CLI is copied to another one.
2. The owner opens the container with an interactive terminal and signs in with
   the command of the vendor. The credential stays inside the container: it is
   written by the vendor's own flow into the home of the CLI.
3. The owner leaves the terminal. The factory never sees the credential, and no
   log of the proof contains it.
4. The container is stopped and removed. The factory starts a fresh container
   for each run and mounts the home of the CLI from a volume that only that CLI
   can read.

Every command below runs on the machine of the owner, with the owner in front
of the terminal. `docker exec -it` gives the owner the terminal; the login
flow of the vendor asks for a browser or a code, and the owner answers it.

## Before the first sign-in

Build the images once:

```sh
proof/agent-clis/build-images.sh
```

The images are pinned and verified at build time, so a login is never written
into an image.

## Claude Code

```sh
docker run -it --rm --name agentcli-claude-login \
  -v agentcli-claude-home:/home/agent \
  agentcli-proof-claude \
  claude
```

Claude Code asks for the account in the terminal (it opens a browser). The
owner signs in with the personal account. Afterwards `/status` inside the
session shows the account and the plan.

Notes:

- The login of a Claude subscription lives in `/home/agent/.claude` of that
  container. It stays there.
- With `ANTHROPIC_BASE_URL` set, Claude Code sends its requests to a gateway
  and does not use the subscription. The proof never sets that variable with a
  real login; it only uses it to point the CLI at the fake model.
- The vendor says: "OAuth authentication is intended exclusively for purchasers
  of Claude Free, Pro, Max, Ultra, Team, and Enterprise subscription plans and
  is designed to support ordinary use of Claude Code and other native
  Anthropic applications."
  (<https://code.claude.com/docs/en/legal-and-compliance>, read on
  2026-12-31)

## Codex

```sh
docker run -it --rm --name agentcli-codex-login \
  -v agentcli-codex-home:/home/agent \
  agentcli-proof-codex \
  codex login
```

The owner signs in with the ChatGPT account (or with an API key, if the
account is a business one). `codex login status` inside the container shows the
state without printing the credential.

Notes:

- The login of Codex lives in `/home/agent/.codex` of that container.
- With a custom `model_provider` in `config.toml`, Codex does not need a
  login of OpenAI at all. The proof uses that path with a fake provider.

## omp

```sh
docker run -it --rm --name agentcli-omp-login \
  -v agentcli-omp-home:/home/agent \
  agentcli-proof-omp \
  omp
```

Inside the session the owner runs `/login` and picks the provider. The
credential is stored by omp under `/home/agent/.omp` of that container.

Notes:

- `omp auth` shows the state of the stored credentials and can export them.
  The owner does not run it in a place where the output is logged.
- The proof reached the fake provider with `ANTHROPIC_BASE_URL` and an API key
  of the provider, which is a path a factory can use without any browser.

## agy (Antigravity CLI)

```sh
docker run -it --rm --name agentcli-agy-login \
  -v agentcli-agy-home:/home/agent \
  agentcli-proof-agy \
  agy login
```

The owner signs in with the Google account. `agy acp --login` is the same
sign-in for the ACP server, and it is the one the factory needs, because the
ACP server of agy refuses to open a session with the error
`-32000 Authentication required` while there is no login.

Notes:

- The login of agy lives under `/home/agent/.gemini` and the application data
  of Antigravity in that container.
- agy needs the Google endpoint: the CLI talks to `daily-cloudcode-pa.googleapis.com`
  by default. The factory must let that host through the egress of the CLI
  container, and nothing else.

## After the sign-in

The factory never copies a home between CLIs. Each run gets:

- a fresh container of that CLI,
- the home of that CLI only, mounted read-write from its own volume,
- no network to anything but its own provider and the sandbox broker.

The Agentes screen of the factory shows the state of each login, and the owner
renews it with the same commands, in the same way, by hand.
