<p align="center">
  <img src="menubar/assets/AppIcon.png" width="108" height="108" alt="Two fish swimming in opposite directions">
</p>
<h1 align="center">agy-switch</h1>
<p align="center">Switch Antigravity CLI accounts and check remaining quota on macOS.</p>

Use the [menu bar app](#menu-bar-app), the interactive terminal UI or a shell command. All three use the same CLI, saved accounts and quota history. The CLI stores saved logins in your macOS login Keychain.

## Terminal

```sh
brew install pi-dal/tap/agy-switch
agy-switch                       # interactive TUI (press n to add an account)
agy-switch add [--no-browser]    # archive current login, sign in with agy, save & sync
agy-switch list [--json]         # * marks the active account
agy-switch label 1 work          # use a short name, omit it to clear
agy-switch use [--no-restart] work  # or next / other / auto
agy-switch rm ACCOUNT            # forget a saved login
```

Accounts can be selected by email, label, unique prefix, one-based list number, `next` (or `other`), or `auto`.
`auto` switches to the saved account with the highest remaining quota verified via `agy usage --json`, skipping exhausted accounts.
The list is sorted by email. Use an email or label in scripts since numbers can change.
Ambiguous matches fail. New labels must be unique, ignoring case. Numbers, `next`, `other` and `auto` are reserved.

Switching accounts in Agy Switch Bar, the TUI, or `agy-switch use [--no-restart] ACCOUNT` automatically restarts running Herdr `agy` sessions (and supervised `agy-switch start`/`run` sessions) onto the new account on their existing conversations (`--conversation=ID`), preserving launch flags (`--dangerously-skip-permissions`, `--model`, `--effort`, `--add-dir`, etc.). Focused idle Herdr `agy` panes restart immediately, background idle panes roll smoothly in the background, and `working` Herdr panes finish their active turn before restarting (`herdr agent wait`). Pass `--no-restart` to switch only future sessions.

TUI keys include `enter` switch, `1-9` switch by visible number, `n` add account, `e` label,
`d` forget, `s` save, `/` filter, `r` refresh, `u` check quota, `?` all keys and `q` quit.

To add a Google account, press `n` in the TUI (`y` opens browser sign-in, `b` uses `--no-browser` code paste) or run `agy-switch add [--no-browser] [--no-restart]`. Both archive the current login first, run official `agy logout` + `agy login`, restore the previous login if you cancel with `Ctrl+C`, and save the new login automatically. You can also run `agy login` manually and save with `agy-switch save` (the TUI picks up new accounts automatically every three seconds).

## Menu bar app

Agy Switch Bar runs on macOS 13 or later on Apple Silicon and Intel. Homebrew installs the CLI dependency automatically.

```sh
brew install --cask pi-dal/tap/agy-switch-bar
open -a "Agy Switch Bar"
```

[Agy Switch Bar v0.4.0](https://github.com/pi-dal/agy-switch/releases/tag/bar-v0.4.0) in light and dark mode with sample accounts. To upgrade, quit the running app and run `brew update && brew upgrade --cask pi-dal/tap/agy-switch-bar`.

<p align="center">
  <img src="docs/images/menubar-light.png" width="47%" alt="Light mode with the Work account stamped In use and quota bars for both accounts">
  <img src="docs/images/menubar-dark.png" width="47%" alt="Dark mode showing the same accounts on an ink blue grid">
</p>

Click the two fish in the menu bar to open the panel. The **In use** stamp shows the active account.

- **Switch accounts.** Click an account card or its **Switch** button (or choose **Switch to Best Quota** from **…** / right-click to live-verify remaining quota and pick automatically). The panel stays open while the CLI confirms the change, then the stamp moves to the new account, the footer reports how many sessions were restarted or queued, and running Herdr `agy` sessions (plus supervised `agy-switch start`/`run` sessions) automatically restart onto the new account on their existing conversations (`--conversation=ID`) with their launch flags preserved — immediately for focused idle panes, smoothly in the background for other idle panes, and after the active turn finishes (`herdr agent wait`) for `working` panes.
- **Check quota.** Each card shows the last reading, its age and time until reset when available (windows whose reset time has already passed are dimmed and marked **Reset**). The menu bar shows the active account’s lowest live cached percentage. Click refresh or press **⌘R** to check that account.
- **Save a login.** Run `agy login` in Terminal, then open the panel and choose **Save Current Account**.
- **Manage accounts.** Click **…** or right-click the menu bar icon to **Switch to Best Quota**, switch an account without restarting running sessions (**Manage Accounts** ▸ **Switch Without Restarting Sessions**), edit labels, forget inactive logins, show full emails or enable **Open at Login**. Emails are masked again when you quit.

The app has no Dock icon or main window. It reads `agy-switch status --json` at startup, on opening and after actions. Only the CLI accesses account data.

The app needs `agy-switch` 0.5.0 or later for auto-switching and session-restart sync (0.4.0 or later for basic account snapshots). If Homebrew kept an older CLI, run `brew update && brew upgrade pi-dal/tap/agy-switch`. For a manual ZIP install, first run `brew install pi-dal/tap/agy-switch`. The menu starts no daemon and does not bundle a second copy of the CLI.

The app is ad-hoc signed and has not been notarized by Apple. macOS may block its first launch. Only install releases you trust.

## CLI JSON interface

Use `agy-switch status --json` for a read-only snapshot. The response contains `api_version` (currently 1), `active` (the signed-in email, or an empty string when signed out), and `accounts` (the same array as `list --json`, including cached usage). The current login may be absent from the saved accounts. Credentials are excluded.

`save`, `use`, `label` and `rm` accept `--json`. Account mutations return the affected `email` (`use --json` also returns `restarted` and `queued` session counts). To target the exact address from a snapshot, run e.g. `agy-switch use --json --exact -- EMAIL`. Put literal arguments after `--`. JSON commands write a single result to stdout on success. Failures exit nonzero with `{"error":{"code":"…","message":"…"}}` on stderr.

## Check remaining quota

```sh
agy-switch usage                 # query the current login via agy usage --json
agy-switch usage --cached        # offline, last reading for each saved account
agy-switch usage --cached --json
```

Select the active account and press `u` in the TUI (or run `agy-switch usage`) to refresh its
reading. Other accounts show their last reading with its age. Direct quota checks never rotate
accounts. A change of identity detected during the query discards the reading.
Only the group, window, remaining fraction, reset time and check time are cached.

## Resume a conversation after switching

In **Herdr**, run `agy` normally. Switching accounts in Agy Switch Bar, the TUI, or `agy-switch use [--no-restart] ACCOUNT` automatically restarts running Herdr `agy` panes onto the new account on their existing conversations (`--conversation=ID`), preserving launch flags (`--dangerously-skip-permissions`, `--model`, `--effort`, `--add-dir`, etc.): focused idle panes restart immediately, background idle panes roll smoothly in the background, and `working` panes finish their active turn (`herdr agent wait`) before restarting.

For plain terminals outside Herdr:

```sh
agy-switch start [AGY ARGS]             # launch agy with automatic quota failover
agy-switch run work [AGY ARGS]          # switch first, then launch agy (or: agy-switch work [AGY ARGS])
agy-switch restart [ACCOUNT]            # queue a switch from inside start/run (defaults to auto)
agy-switch resume [ACCOUNT] [AGY ARGS]  # after exiting bare agy, switch and reopen last conversation
```

`start` and `run` (or shorthand `agy-switch ACCOUNT [AGY ARGS]`) supervise `agy` in a plain terminal. Non-session launch flags (`--dangerously-skip-permissions`, `--model`, `--effort`, `--add-dir`, etc.) are preserved across restarts, while initial prompts and session-targeting flags are stripped so they are not replayed.

- **Automatic switch sync & quota failover.** Supervised `start`/`run` sessions automatically restart onto the new account when you switch in Agy Switch Bar, the TUI, or `agy-switch use`. When `agy` exits normally with a quota bucket at `<= 1%`, the wrapper also switches via `auto` to the saved account with the highest remaining quota verified via `agy usage --json` and resumes the same conversation (`agy --conversation=ID`).
- **Queued in-session restart.** Run `agy-switch restart [ACCOUNT]` (omitting `ACCOUNT` or passing `auto` picks a quota-verified account) inside a supervised conversation (`ANTIGRAVITY_CONVERSATION_ID`), then exit `agy` normally to switch and resume.
- **Bare `agy` sessions.** After exiting an unwrapped `agy` session outside Herdr, run `agy-switch resume [ACCOUNT] [AGY ARGS]`. It looks up the current directory's last conversation (`last_conversations.json`), picks a healthy account (default `auto`), and launches `agy --conversation=ID`.

The destination account must be able to open the conversation.

## How it works
- agy's login lives in the login Keychain: service `gemini`, account `antigravity`,
  value `go-keyring-base64:<base64 JSON {token, auth_method, id_token_email}>`. The Antigravity desktop app shares it.
- Each saved account is a Keychain item under service `agy-switch` (account = email). Non-secret metadata: `~/.config/agy-switch/profiles.json`.
- Keychain access goes through `/usr/bin/security` like go-keyring does. Writes pass the secret through stdin to keep it out of process arguments.
- Before every switch the active credential is snapshotted to its own profile, so tokens refreshed by running sessions are not lost.
- Fallback files `~/.gemini/antigravity-cli/antigravity-oauth-token` and `~/.gemini/jetski-standalone-oauth-token` are rewritten only if they already exist. Running sessions can rewrite them with a stale identity (new agy sessions then start under the wrong account), so the TUI realigns them with the Keychain login when the accounts diverge.
- Switching accounts in Agy Switch Bar, the TUI, or `agy-switch use` (without `--no-restart`) reconciles running Herdr `agy` panes and supervised `agy-switch start`/`run` sessions onto the new account (`--conversation=ID` with launch flags preserved): focused idle Herdr panes stop gracefully (`SIGTERM` plus a `presence/<ID>.lock` release check) and relaunch immediately, background idle panes roll in a detached background sync, and `working` Herdr panes wait for their turn to finish (`herdr agent wait`) before restarting.
- Unwrapped `agy` sessions running in plain terminals outside Herdr keep their account until restarted. Restart them (or run under `agy-switch start`/`run`) when switching or adding accounts: running sessions refresh their own identity back into the shared Keychain slot on token expiry and can overwrite a switch or a brand-new sign-in.

[missuo/agyx](https://github.com/missuo/agyx) inspired session restart and the menu bar’s account cards.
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

The menu bar app uses MyGo in a separate Go module. Quit any running copy of Agy Switch Bar first. To run against local CLI changes on macOS with Go 1.27.3+ and the Command Line Tools, use

```sh
go build -o agy-switch .
(cd menubar && PATH="$PWD/..:$PATH" go run .)
```

Run `(cd menubar && go test ./...)` to test the panel. If you edit the SVG icons in `menubar/assets/`, run `(cd menubar && go generate)` to regenerate the app and menu bar PNGs. The menu bar uses a separate monochrome template so macOS can tint it.

Run `scripts/build-bar.sh 0.4.0` to build the universal app and ZIP in `dist/menubar/`. Menu bar releases use separate `bar-vX.Y.Z` tags and the `agy-switch-bar` cask. Keep the CLI release marked latest.

## Releasing the CLI

Push a version tag; CI does the rest:

```sh
git tag -a v0.2.0 -m "agy-switch 0.2.0" && git push origin v0.2.0
```

`.github/workflows/release.yml` tests, builds the universal binary (`scripts/release.sh`),
attaches it to the GitHub release, then updates, audits, installs and tests
`Formula/agy-switch.rb` in [pi-dal/homebrew-tap](https://github.com/pi-dal/homebrew-tap) before pushing it
(with the `HOMEBREW_TAP_SSH_KEY` deploy key). Run the workflow manually with a tag for a dry run.
