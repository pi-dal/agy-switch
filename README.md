# agy-switch

TUI + CLI to switch the Google account used by the Antigravity CLI (`agy`) on macOS.

```sh
brew install pi-dal/tap/agy-switch
agy-switch                       # interactive TUI
agy login                        # sign in with the official agy CLI
agy-switch save                  # archive the current agy login
agy-switch list [--json]         # * marks the active account
agy-switch label 1 work          # use a short name, omit it to clear
agy-switch use work
agy-switch rm ACCOUNT            # forget a saved login
```

Accounts can be selected by email, label, unique prefix, one-based list number or `next`.
The list is sorted by email. Use an email or label in scripts since numbers can change.
Ambiguous matches fail. New labels must be unique, ignoring case. Numbers and `next` are reserved.

TUI keys include `enter` switch, `1-9` switch by visible number, `e` label, `d` forget,
`s` save, `/` filter, `r` refresh, `u` check quota, `?` all keys and `q` quit.

Use `agy login` or `agy login --no-browser` to sign in. To change accounts manually, save your current login first, then use `agy logout` and `agy login`. Run `agy-switch save` after signing in. The TUI also picks up new accounts automatically every three seconds.

## Menu bar app

[Agy Switch Bar](https://github.com/pi-dal/agy-switch/releases/tag/bar-v0.2.0) is a macOS 13+ menu bar frontend for Intel and Apple Silicon. Homebrew installs the `agy-switch` CLI as a dependency. Both the menu and terminal use the same executable.

```sh
brew install --cask pi-dal/tap/agy-switch-bar
open -a "Agy Switch Bar"
```

Click the two arrows in the menu bar. The checkmark identifies the account for new sessions. Choose another saved account to switch. Sign in with `agy login` in Terminal and choose **Save Current Account** to save a new login. The app has no Dock icon or main window. **Open at Login** is optional.

The menu calls `agy-switch status --json` when opened. Only the CLI reads or writes account data. Choose **Check Quota** to request a fresh reading via the CLI, or hover over an account for its cached quota. In **Manage Accounts**, select an account to edit its label or forget an inactive login. **Show Full Emails** reveals masked addresses for this launch.

The app needs `agy-switch` 0.4.0 or later. If Homebrew kept an older CLI, run `brew update && brew upgrade pi-dal/tap/agy-switch`. For a manual ZIP install, first run `brew install pi-dal/tap/agy-switch`. The menu starts no daemon and does not bundle a second copy of the CLI.

The app is ad-hoc signed and has not been notarized by Apple. macOS may block its first launch. Only install releases you trust.

## CLI JSON interface

Use `agy-switch status --json` for a read-only snapshot. The response contains `api_version` (currently 1), `active` (the signed-in email, or an empty string when signed out), and `accounts` (the same array as `list --json`, including cached usage). The current login may be absent from the saved accounts. Credentials are excluded.

`save`, `use`, `label` and `rm` accept `--json` and return the affected `email`. To target the exact address from a snapshot, run e.g. `agy-switch use --json --exact -- EMAIL`. Put literal arguments after `--`. JSON commands write a single result to stdout on success. Failures exit nonzero with `{"error":{"code":"…","message":"…"}}` on stderr.

## Check remaining quota

```sh
agy-switch usage                 # query the current login via agy usage --json
agy-switch usage --cached        # offline, last reading for each saved account
agy-switch usage --cached --json
```

Only an explicit check runs the official quota command. Select the active account and press
`u` in the TUI to refresh it. Other accounts show their last reading with its age. Quota checks
never rotate accounts. A change of identity detected during the query discards the reading.
Only the group, window, remaining fraction, reset time and check time are cached.

## Resume a conversation after switching

```sh
agy-switch start                 # launch agy with the current login
agy-switch run work              # switch first, then launch agy
agy-switch restart personal      # run from inside the launched agy conversation
```

`start` and `run` forward extra arguments to the first launch. A restart queues one request
in a private temporary directory and requires `ANTIGRAVITY_CONVERSATION_ID`. Exit agy normally
to switch and resume via `agy --conversation=ID`. The wrapper waits for a successful exit,
leaves other processes alone and never replays the original prompt or permission flags.
The destination account must be able to open the conversation. If the agy sandbox prevents
the request, exit and use `agy-switch run personal --conversation=ID` from your terminal.

## How it works
- agy's login lives in the login Keychain: service `gemini`, account `antigravity`,
  value `go-keyring-base64:<base64 JSON {token, auth_method, id_token_email}>`. The Antigravity desktop app shares it.
- Each saved account is a Keychain item under service `agy-switch` (account = email). Non-secret metadata: `~/.config/agy-switch/profiles.json`.
- Keychain access goes through `/usr/bin/security` like go-keyring does. Writes pass the secret through stdin to keep it out of process arguments.
- Before every switch the active credential is snapshotted to its own profile, so tokens refreshed by running sessions are not lost.
- Fallback files `~/.gemini/antigravity-cli/antigravity-oauth-token` and `~/.gemini/jetski-standalone-oauth-token` are rewritten only if they already exist. Running sessions can rewrite them with a stale identity (new agy sessions then start under the wrong account), so the TUI realigns them with the Keychain login when the accounts diverge.
- Running `agy` sessions keep their account until restarted. **Restart them before adding or switching accounts**: they refresh their own identity back into the shared slot on every token expiry and can undo a switch minutes later — including overwriting a brand-new sign-in before it can be saved.

Session restart was inspired by [missuo/agyx](https://github.com/missuo/agyx).
The original switching design follows [tyuan511/agy-switcher](https://github.com/tyuan511/agy-switcher) (`ClientCredentials.swift`, `CredentialStorage.swift`).

## Terms of use

agy-switch is not affiliated with or endorsed by Google, and account switching is not an official agy feature
(the official way is `/logout` then `/login` in agy).
The [Google Antigravity Additional Terms](https://antigravity.google/terms) prohibit using Antigravity
credentials (such as OAuth tokens) in third-party software outside the official Antigravity runtime, and
sharing or pooling entitlements across multiple users. agy-switch never sends tokens anywhere and never calls
Google directly. It copies login credentials locally.
Only the official agy executable uses them for network requests.
The terms do not settle whether that counts as "using" credentials. Use it at your own risk, only with your
own accounts, and not to get around usage limits; violations can lead to suspension of Antigravity access.

## Development

Tests (`go test ./...`) use throwaway Keychain services and never touch the real entry.

The menu bar app uses MyGo in a separate Go module. To run against local changes, build the CLI with `go build -o agy-switch .` in the repository root, then run `(cd menubar && PATH="$PWD/..:$PATH" go run .)`. On macOS with Go 1.27.3+ and the Command Line Tools, run `(cd menubar && go test ./...)` and `scripts/build-bar.sh 0.2.0` to build the universal app and ZIP in `dist/menubar/`. Menu bar releases use separate `bar-vX.Y.Z` tags and the `agy-switch-bar` cask. Keep the CLI release marked latest.

## Releasing the CLI

Push a version tag; CI does the rest:

```sh
git tag -a v0.2.0 -m "agy-switch 0.2.0" && git push origin v0.2.0
```

`.github/workflows/release.yml` tests, builds the universal binary (`scripts/release.sh`),
attaches it to the GitHub release, then updates, audits, installs and tests
`Formula/agy-switch.rb` in [pi-dal/homebrew-tap](https://github.com/pi-dal/homebrew-tap) before pushing it
(with the `HOMEBREW_TAP_SSH_KEY` deploy key). Run the workflow manually with a tag for a dry run.
