# What the installer tells programs

For scripts, monitoring and coding agents on a server of its own. These three commands change nothing and print one JSON document on standard output, also when they fail: without root, before an installation, or when the settings cannot be read. They print no password, key, token or claim link.

| Command | Exit code 0 means |
|---|---|
| `sudo sellright status --json` | installed, and the service answers |
| `sudo sellright preflight --json` | nothing on this server stands in the way; before an installation add `--domain NAME`, and `--storefront NAME` or `--no-tls` as you will install |
| `sudo sellright update --check --json` | the newest version could be read; `updateAvailable` says whether it is newer |

- `schema` is `1`. New fields may be added under the same number; it goes up when a field changes or goes away.
- Any other exit code means no. With `1` the document says why in `problem`, and fields that could not be found out are missing, empty or `false`. `2` is a wrong option: it is explained on standard error, and there is no document.
- `problem` says in words what is wrong. Read `healthy`, `ok` and `updateAvailable` for decisions, not the words.
- A preflight probe has an `area` (`machine`, `local`, `dns`, `certificate`, `proxy`) and a `result`: `pass`, `fail`, `skip`, or `warn` for something only you can judge. Behind a CDN, a proxy or NAT a domain leads to another address than this server's, so the preflight says where it leads and does not judge it.
- `install.sh --no-input` never asks. It stops and names the argument that is missing.

The first administrator's link is not in these answers. `sudo sellright setup-link` prints it; give it only to the owner.
