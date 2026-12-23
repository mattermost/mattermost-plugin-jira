# Plugin v2 permissions

Risk tier: **Elevated**. No direct database access. `plugin.json` holds the full list; this page explains the entries that raise the tier or are not obvious.

| Entry | Why |
| --- | --- |
| `posts:read` (Elevated) | Creating an issue from a post and attaching a post as a comment read that post. No message hook is used. |
| `posts:write` (Elevated) | Posts notifications and command results. |
| `channels:read` (Standard) | `UserHasLeftChannel` removes the subscriptions of a channel when its last member leaves. It arrives through `DeliverEvent`. |
| `OnInstall` | Starts the setup wizard for the user who installed the plugin during onboarding. |
| `plugins:read`, `plugins:write` (Standard) | Checks whether Autolink is active; `/jira v2revert` disables this plugin when it finishes. |

Autolink links are not installed automatically, because Plugin v2 cannot call other plugins.

A server with Plugin v2 turned off refuses this bundle. `make dist-v1` also builds a `-v1` bundle with the same files and a v1 manifest for those servers.
