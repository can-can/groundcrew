# Adapters

An adapter connects a task platform (an issue tracker, a chat, ...) to the broker. Each folder here is
one adapter, and its name is the name of the platform. The file `manifest.json` in it says what the
platform can do. The broker reads the manifests at its start.

| Folder | Platform | How to use it |
|---|---|---|
| `multica` | Multica | `docs/multica.md` |
| `github-issues` | GitHub issues | `docs/github-issues.md` |

To write an adapter: `docs/adapters.md`. To add one to an installation:
`sh scripts/onboard.sh platform add NAME`.
