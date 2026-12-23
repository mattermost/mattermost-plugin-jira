# Plugin v2 permissions

Risk tier: **Elevated**. No direct database access. `plugin.json` holds the full list; this page explains the entries that raise the tier or are not obvious.

| Entry | Why |
| --- | --- |
| `posts:read` (Elevated) | Creating an issue from a post and attaching a post as a comment read that post. No message hook is used. |
| `posts:write` (Elevated) | Posts notifications and command results. |
| `egress_hosts: ["*"]` (Elevated) | Connects to the Jira servers that a System Admin installs. `*` covers public addresses only: a Jira server on a private address also needs an egress rule from the cluster administrator. |
| `channels:read` (Standard) | `UserHasLeftChannel` removes the subscriptions of a channel when its last member leaves. It arrives through `DeliverEvent`. |
| `OnInstall` | Starts the setup wizard for the user who installed the plugin during onboarding. |
| `plugins:read`, `plugins:write` (Standard) | Checks whether Autolink is active; `/jira v2revert` disables this plugin when it finishes. |

Attached files are read as the user, with a token from Core that is valid for 30 seconds. If uploading takes longer, the remaining files fail and the user gets a message.

Autolink links are not installed automatically, because Plugin v2 cannot call other plugins.

A server with Plugin v2 turned off refuses this bundle. `make dist-v1` also builds a `-v1` bundle with the same files and a v1 manifest for those servers.
