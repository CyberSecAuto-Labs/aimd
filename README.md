<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/aimd-logo-dark.png">
    <img src="docs/assets/aimd-logo.png" alt="aimd" width="320">
  </picture>
</p>

<p align="center">
  <a href="https://github.com/CyberSecAuto-Labs/aimd/actions/workflows/ci.yml"><img src="https://github.com/CyberSecAuto-Labs/aimd/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/CyberSecAuto-Labs/aimd/releases/latest"><img src="https://img.shields.io/github/v/release/CyberSecAuto-Labs/aimd?sort=semver" alt="Latest release"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/CyberSecAuto-Labs/aimd" alt="Go version"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache%202.0-blue.svg" alt="License"></a>
</p>

Keep your private AI context files (`CLAUDE.md`, `AGENTS.md`, a folder of notes) out of shared repos, and save them, with their history, in a private Git repository of your own.

## Quick example

```bash
aimd track AGENTS.md notes/     # hide them from the project's Git, and save them
aimd save                       # save and push what changed
aimd log notes/plan.md          # list the saved versions
aimd restore notes/plan.md      # go back to the last save
```

Your files stay ordinary files, right where they are. They no longer show up in `git status`, but your AI tools can still find, read and edit them.

> **Save before you switch branches or clean up.** Git takes hidden files for unimportant ones. Switching to a branch that has a file with the same name replaces yours without a warning, and `git clean -x` or `-X` deletes them. aimd can bring back what was saved, but not what you wrote since. See [Git commands that replace or delete your files](docs/features.md#git-commands-that-replace-or-delete-your-files).

## Why aimd

AI coding tools like Claude, Codex, Cursor and GitHub Copilot read context files (`CLAUDE.md`, `AGENTS.md`, `.cursor/rules`) to understand your codebase. These files often contain things you can't or don't want to commit to a shared repository: client-specific notes, personal preferences, or plans.

If you just leave them out of Git, one wrong command loses them for good. **aimd** keeps them out of the project's repository, and still gives them a history and a backup.

## Install

Install via Homebrew, a Linux package, or from source.

**Homebrew (macOS / Linux):**

```bash
brew install CyberSecAuto-Labs/tap/aimd
```

**Linux packages (Debian/Ubuntu `.deb`, Fedora/RHEL `.rpm`):**

Run the install script — it detects your architecture and package manager, downloads the
matching `.deb`/`.rpm` from the latest release, checks it against the release's
`checksums.txt`, and installs it:

```bash
curl -fsSL https://raw.githubusercontent.com/CyberSecAuto-Labs/aimd/main/scripts/install.sh | sh
```

The packages install the `aimd` binary plus bash, zsh, and fish completions. Prebuilt
`tar.gz` archives, a `checksums.txt`, and per-archive CycloneDX SBOMs are also attached to
every release.

Releases after `v0.1.0-alpha.10` also carry signed build provenance. A checksum only shows
that a download is intact; provenance shows that this repository's release workflow built
it. To check a downloaded file with the [GitHub CLI](https://cli.github.com):

```bash
gh attestation verify <file> --repo CyberSecAuto-Labs/aimd
```

> **macOS note:** the binary is not yet signed/notarized with an Apple Developer ID, so
> Gatekeeper may block it with an "Apple could not verify 'aimd' is free of malware"
> prompt. Homebrew installs clear this automatically. If you download a `tar.gz` archive
> directly, strip the quarantine attribute after extracting:
>
> ```bash
> xattr -dr com.apple.quarantine ./aimd
> ```

**From source:**

Clone the repository, then build and install with the Go toolchain (Go 1.26+):

```bash
git clone https://github.com/CyberSecAuto-Labs/aimd.git
cd aimd
go install .
```

`go install` places the binary in `$GOBIN` (defaults to `~/go/bin` — make sure it's on
your `PATH`). To install the latest tagged version without cloning:

```bash
go install github.com/CyberSecAuto-Labs/aimd@latest
```

Shell completions are available via the built-in command, e.g. `aimd completion zsh`.

## Quickstart

Create a new, empty, private repository on GitHub, GitLab or any other Git server. Then:

```bash
# 1. Once per machine
aimd init git@github.com:you/my-context.git

# 2. In each project: say which files are yours
cd ~/code/my-project
aimd track CLAUDE.md notes/

# 3. After working on them
aimd save

# Or let aimd do that by itself, for all projects
aimd watch
```

`aimd status` shows what is not saved yet, and `aimd doctor` checks that everything works.

**Upgrading from `v0.1.0-alpha.12` or older?** Those versions replaced your files with symlinks, and the new one needs a new, empty repository. Follow [these steps](docs/upgrading.md), which keep your files hidden from Git all the time. Do not run `aimd reset` with the old version: it shows your files to Git.

## How it works

```mermaid
flowchart LR
    files["Your files<br>in the project"] -->|"aimd save"| store["Private store<br>~/.aimd/store"]
    store -->|push| remote["Your private<br>Git repository"]
    store -->|"aimd restore"| files
```

- **Hidden from Git:** aimd lists your files in `.git/info/exclude`, which is never committed. It checks that Git really ignores them, and warns you if a rule in the project shows them anyway.
- **Found by search:** tools built on ripgrep skip what Git ignores, so aimd also writes an `.ignore` file that brings your files back. That file is hidden from Git as well. If the project already has its own `.ignore`, aimd leaves it alone and says so. This is a convenience: another rule, for example in `.rgignore`, can still leave a file out.
- **Saved one way:** a save copies from the project to the store and pushes. It never changes files in the project. Only `aimd restore` does that, and it saves your current version first.
- **Careful with secrets and deletions:** aimd asks before it saves something that [looks like a secret](docs/features.md#secrets), and before it records several files as deleted.
- **Plain Git:** the store is an ordinary Git repository with your files in it. You can read it without aimd.

## Commands

See [docs/features.md](docs/features.md) for the details.

| Command | What it does |
|---|---|
| [`aimd init`](docs/features.md#aimd-init) | Set up aimd with your private repository |
| [`aimd track`](docs/features.md#aimd-track) | Start saving files or folders |
| [`aimd save`](docs/features.md#aimd-save) | Save what changed, and push it |
| [`aimd restore`](docs/features.md#aimd-restore) | Put saved files back, from any version |
| [`aimd log`](docs/features.md#aimd-log) | List the saved versions |
| [`aimd status`](docs/features.md#aimd-status) | Show what changed and what needs attention |
| [`aimd watch`](docs/features.md#aimd-watch) | Save every project by itself |
| [`aimd doctor`](docs/features.md#aimd-doctor) | Check that everything works |
| [`aimd untrack`](docs/features.md#aimd-untrack) | Stop saving a file or folder |
| [`aimd relocate`](docs/features.md#aimd-relocate) | Tell aimd that a project moved |
| [`aimd remove`](docs/features.md#aimd-remove) | Stop saving a whole project |
| [`aimd reset`](docs/features.md#aimd-reset) | Undo aimd's changes before uninstalling |

## FAQ

**Can my files end up in the project's repository?**
Git ignores them, so `git add .` skips them. That does not help in three cases:

- a rule in the project's own `.gitignore`, such as `!AGENTS.md`, shows them anyway
- the project's Git already has the file
- somebody runs `git add -f`

aimd cannot prevent these, but `aimd track`, `aimd save`, `aimd watch` and `aimd status` warn you about the first two. If you see such a warning, check `git status` before you run `git add .`.

**Does aimd keep two machines in step?**
No. It saves the files of one machine. Another machine can use the same private repository to get files back with `aimd relocate` and `aimd restore`, but aimd never merges changes. If two machines save to it, even in different projects, aimd notices, stops pushing and asks. After a yes, **this machine's files continue in every project**, also in those that only the other machine changed. The other versions stay in the history of the repository.

**Does it work outside Git repositories?**
Yes. The folder in which you first run `aimd track` becomes the project. If you make it a Git repository later, run `aimd relocate` right after `git init`, before `git add`: until then, Git can see your files.

**What if I am offline?**
Saves are kept on your machine and pushed next time.

**What does it not save?**
Files over 50 MiB, symlinks, and Git checkouts inside a tracked folder. `aimd status` lists them.

**Do I need a special server?**
No, any Git server works, also your own.

## License

[Apache 2.0](LICENSE)
