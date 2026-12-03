# agy-switch

TUI + CLI to switch the Google account used by the Antigravity CLI (`agy`) on macOS.

```sh
brew install pi-dal/tap/agy-switch
agy-switch            # TUI
agy-switch list | save | use EMAIL | rm EMAIL | label EMAIL [TEXT]
```

TUI keys: `enter` switch · `1-9` quick switch · `n` add account · `e` label · `d` forget ·
`s` save current · `/` filter · `r` refresh · `?` all keys · `q` quit.
The view refreshes every 3 s, so a sign-in made in agy (`/login`) appears and is saved automatically.

How it works
- agy's login lives in the login Keychain: service `gemini`, account `antigravity`,
  value `go-keyring-base64:<base64 JSON {token, auth_method, id_token_email}>`. The Antigravity desktop app shares it.
- Each saved account is a Keychain item under service `agy-switch` (account = email). Non-secret metadata: `~/.config/agy-switch/profiles.json`.
- All Keychain access goes through `/usr/bin/security` like go-keyring does (same partition, no prompts); secrets are written over stdin, never argv or disk.
- Before every switch the active credential is snapshotted to its own profile, so tokens refreshed by running sessions are not lost.
- Fallback files `~/.gemini/antigravity-cli/antigravity-oauth-token` and `~/.gemini/jetski-standalone-oauth-token` are rewritten only if they already exist. Running sessions can rewrite them with a stale identity (new agy sessions then start under the wrong account), so the TUI realigns them with the Keychain login whenever they diverge.
- Adding an account uses agy's own `/logout` + `/login` (one browser sign-in per account); switching afterwards needs no browser. After agy exits, the new sign-in is polled for up to 30 s and verified in the Keychain before it counts as added, because a running session's token refresh can overwrite the fresh sign-in in the shared credential slot.
- Running `agy` sessions keep their account until restarted. **Restart them before adding or switching accounts**: they refresh their own identity back into the shared slot on every token expiry and can undo a switch minutes later — including overwriting a brand-new sign-in before it can be saved.

Reference: switching design follows [tyuan511/agy-switcher](https://github.com/tyuan511/agy-switcher) (`ClientCredentials.swift`, `CredentialStorage.swift`).

## Terms of use

agy-switch is not affiliated with or endorsed by Google, and account switching is not an official agy feature
(the official way is `/logout` then `/login` in agy).
The [Google Antigravity Additional Terms](https://antigravity.google/terms) prohibit using Antigravity
credentials (such as OAuth tokens) in third-party software outside the official Antigravity runtime, and
sharing or pooling entitlements across multiple users. agy-switch never sends tokens anywhere and never calls
Google: it only moves agy's own login between Keychain items, and agy is the only program that uses them.
The terms do not settle whether that counts as "using" credentials. Use it at your own risk, only with your
own accounts, and not to get around usage limits; violations can lead to suspension of Antigravity access.

## Development

Tests (`go test ./...`) use throwaway Keychain services and never touch the real entry.

## Releasing

Push a version tag; CI does the rest:

```sh
git tag -a v0.2.0 -m "agy-switch 0.2.0" && git push origin v0.2.0
```

`.github/workflows/release.yml` tests, builds the universal binary (`scripts/release.sh`),
attaches it to the GitHub release, then updates, audits, installs and tests
`Formula/agy-switch.rb` in [pi-dal/homebrew-tap](https://github.com/pi-dal/homebrew-tap) before pushing it
(with the `HOMEBREW_TAP_SSH_KEY` deploy key). Run the workflow manually with a tag for a dry run.
