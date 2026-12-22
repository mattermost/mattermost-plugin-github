# Plugin v2 permissions

Risk tier: **Elevated**. No direct database access. `plugin.json` holds the full list; this page explains the entries that raise the tier or are not obvious.

| Entry | Why |
| --- | --- |
| `posts:read` (Elevated) | `MessageWillBePosted` expands GitHub links into code previews. Creating issues, attaching comments and syncing reactions read the post. |
| `posts:write` (Elevated) | Posts notifications, command results and previews. |
| `users:write` (Elevated) | Removes the old `git_user` user property when an account is disconnected. |
| `ReactionHasBeenAdded`, `ReactionHasBeenRemoved` | Copies reactions on GitHub notifications to GitHub. Both arrive through `DeliverEvent`. |
| `cluster:broadcast` (Standard) | Tells other servers that OAuth or the webhook test finished. |

`ReceiveReplicaEvent` is not declared: Mattermost does not call it and refuses to start a plugin that declares it. Until it does, the setup wizard and OAuth can miss a completion that another server received.
