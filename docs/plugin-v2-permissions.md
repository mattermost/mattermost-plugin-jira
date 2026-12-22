# Plugin v2 permissions

Risk tier: **Elevated**. No direct database access. `plugin.json` holds the full list; this page explains the entries that raise the tier or are not obvious.

| Entry | Why |
| --- | --- |
| `posts:read` (Elevated) | Creating an issue from a post and attaching a post as a comment read that post. No message hook is used. |
| `posts:write` (Elevated) | Posts notifications and command results. |
| `UserHasLeftChannel` | Removes the subscriptions of a channel when its last member leaves. It arrives through `DeliverEvent`. |
| `plugins:read`, `plugins:write` (Standard) | Checks whether Autolink is active; `/jira v2revert` disables this plugin when it finishes. |
