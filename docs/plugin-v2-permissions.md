# Plugin v2 permissions

Risk tier: **Elevated**. No direct database access. `plugin.json` holds the full list; this page explains the entries that raise the tier or are not obvious.

| Entry | Why |
| --- | --- |
| `posts:read` (Elevated) | `MessageWillBePosted` expands GitHub links into code previews. Creating issues, attaching comments and syncing reactions read the post. |
| `posts:write` (Elevated) | Posts notifications, command results and previews. |
| `users:write` (Elevated) | Removes the old `git_user` user property when an account is disconnected. |
| `reactions:read` | `ReactionHasBeenAdded` and `ReactionHasBeenRemoved` copy reactions on GitHub notifications to GitHub. Both arrive through `DeliverEvent`. |
| `cluster:broadcast` (Standard) | Tells the other servers that OAuth or the webhook test finished. They receive it through `ReceiveReplicaEvent`, and so does the sender. |
| `OnInstall` | Starts the setup wizard for the user who installed the plugin during onboarding. |
