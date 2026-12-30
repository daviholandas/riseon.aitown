# Bright dispatcher

The dispatcher reads GitHub issues, runs Hermes over a Unix socket, publishes pull requests and serves the authenticated dashboard on the same HTTPS origin. The owner merges the pull request.

See the [dispatcher setup and failure handling guide](../../v2/dispatcher.md) for GitHub App permissions, Compose configuration, owner approvals, and recovery from interrupted runs.
