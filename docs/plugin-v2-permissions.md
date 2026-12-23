# Plugin v2 permissions

Risk tier: **Elevated**. No direct database access. `plugin.json` holds the full list; this page explains the entries that raise the tier or are not obvious.

| Entry | Why |
| --- | --- |
| `posts:read` (Elevated) | `MessageWillBePosted` expands GitHub links into code previews. Creating issues, attaching comments and syncing reactions read the post. |
| `posts:write` (Elevated) | Posts notifications, command results and previews. |
| `users:write` (Elevated) | Removes the old `git_user` user property when an account is disconnected. |
| `egress_hosts: ["*"]` (Elevated) | Connects to github.com, or to the GitHub Enterprise server that a System Admin sets. `*` covers public addresses only: a GitHub Enterprise server on a private address also needs an egress rule from the cluster administrator. |
| `reactions:read` | `ReactionHasBeenAdded` and `ReactionHasBeenRemoved` copy reactions on GitHub notifications to GitHub. Both arrive through `DeliverEvent`. |
| `cluster:broadcast` (Standard) | Tells the other servers that OAuth or the webhook test finished. They receive it through `ReceiveReplicaEvent`, and so does the sender. |
| `OnInstall` | Starts the setup wizard for the user who installed the plugin during onboarding. |

A server with Plugin v2 turned off refuses this bundle. `make dist-v1` also builds a `-v1` bundle with the same files and a v1 manifest for those servers.

The pre-registered GitHub application needs the environment variable `MM_PLUGINSETTINGS_CHIMERAOAUTHPROXYURL` on the Mattermost server. Mattermost v12 removed the config setting of that name.
