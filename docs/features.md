# aimd commands

`aimd <command> --help` shows a shorter version of this page.

These flags work with every command:

| Flag | Description |
|---|---|
| `--dry-run` | Show what would happen, without changing anything. Not for `aimd watch` |
| `--machine` | Name of this machine. Without it, aimd uses the name saved by `aimd init` |
| `--store` | Folder of the private store |
| `--verbose`, `-v` | Show more details |
| `--color` | `auto`, `always` or `never` |

aimd keeps its own files in `~/.aimd`, or in the folder that the environment variable `AIMD_HOME` names.

**Questions.** Some commands ask before they go on. `--yes` answers yes to every question. If nobody can answer, for example in a script or when an AI agent runs aimd, it leaves out what it would have to ask about, does the rest, and says so.

`--dry-run` asks nothing either, and shows what would be left out. With `--yes` as well, it shows what `--yes` would do.

**Exit status.** A file that is left out is a warning, not an error. Look for lines with ⚠, or run `aimd status`.

---

## aimd init

Set up aimd with your private repository.

```
aimd init [<url>]
```

Use a new, empty repository, or one that aimd already uses on another machine. aimd refuses one that holds anything else, because others may be able to read it. It also refuses a repository written by `v0.1.0-alpha.12` or older.

The name of this machine is saved with each version. Choose another one with `--machine`.

## aimd track

Start saving files or folders of this project.

```
aimd track <path>...
```

aimd hides the files from the project's Git, checks that Git really ignores them, and saves them. They stay where they are, as ordinary files. New files in a tracked folder are saved too.

```
$ aimd track AGENTS.md notes/
✓ Tracking AGENTS.md
✓ Tracking notes/ (12 files, new ones included)
⚠ notes/api.md is already in this project's Git, so it can't be hidden
✓ Pushed to your private store
```

In a Git repository, the repository is the project. Elsewhere, the folder in which you first run `aimd track` becomes the project.

If you run `git init` in such a folder later, run `aimd relocate` right after it, before `git add`. Until then, Git can see your files, and what earlier restores kept in `.aimd-restore`.

`aimd track` also saves the other tracked files of the project, like `aimd save`, and pushes them.

Inside a tracked folder, aimd leaves out:

- files that look like [secrets](#secrets), until you agree
- files over 50 MiB
- symlinks, and folders that are Git checkouts of their own. If a tracked folder becomes one later, its own Git can see your files, and aimd warns you
- what you untracked

| Flag | Description |
|---|---|
| `--yes`, `-y` | Answer yes to every question, also about secrets |

### Secrets

aimd asks before it saves:

- `.env` and `.env.*`, but not `.env.example`
- `id_rsa`, and files that end in `.pem`, `.key` or `.p12`
- any file with a private key in it (`-----BEGIN … PRIVATE KEY-----`)

Nothing else counts as a secret: a password in `notes.txt` is saved without a question. aimd remembers your answer, also when the file changes, but asks again about a new private key. Files you said no to are left out of search as well. A new one can be found by search until the next save.

### Renaming a tracked file or folder

The rule that hides `notes/` from Git does not know that you renamed it to `ideas/`, so **Git can see your files under the new name** until the next save:

```
$ aimd save
? notes/ is now ideas/, where Git can see it. Hide and save it there? [y/N] y
✓ Tracking ideas/ instead of notes/
✓ Saved 12 new
```

aimd recognizes files by their content, so at least half of a folder must be unchanged. The background service cannot ask, and shows a notification about a minute after you renamed something. Do not run `git add .` before you have answered.

This needs a Git repository: in a plain folder, aimd only asks whether the old files are deleted. The versions saved before are listed under the old name, for example with `aimd log notes`.

### Git commands that replace or delete your files

Git takes hidden files for unimportant ones:

- **Switching to another branch** that has a file with the same name replaces yours without a warning. `aimd track` and `aimd status` tell you which files and branches that concerns.
- **`git clean -x` and `git clean -X`** delete your files.

aimd can only bring back what was saved, so run `aimd save` first. `aimd service` and `aimd watch` save with a delay of a minute or more.

If it has happened, do not count on the last save: a save in the meantime, also one in the background, has recorded the other file, or that yours is gone. Go back to the branch where the file was yours, and choose the version:

```bash
aimd log AGENTS.md                         # find the last version that was yours
aimd restore AGENTS.md --version 7be03d1
```

## aimd save

Save the tracked files of this project, and push them.

```
aimd save [--all]
```

```
$ aimd save
✓ Saved 2 changed, 1 new, 1 deleted
✓ Pushed to your private store
```

A save never changes files in the project. Without a connection, it is kept on this machine and pushed next time.

aimd asks:

- before it saves a file that looks like a secret. It remembers the answer
- before it follows a tracked file or folder that you [renamed](#renaming-a-tracked-file-or-folder)
- before it records more than one file as deleted, or a tracked folder that is gone or empty. That could also be a drive that is not connected
- before it goes on after another machine has saved something, in any project. Until you answer, saves stay on this machine. After a yes, this machine's files continue **in every project**. A project that only the other machine has is not in the newest save any more. All of its versions stay in the history of the repository

With `--yes`, all of these are answered with yes, the last one too.

A single file that is gone counts as deleted without a question. Its saved versions stay in the history.

| Flag | Description |
|---|---|
| `--all` | Save every project on this machine |
| `--yes`, `-y` | Answer yes to every question |

## aimd restore

Put saved files back.

```
aimd restore                            # put back missing files, leave the others alone
aimd restore <path>...                  # replace them with the last save
aimd restore <path> --version <id>      # replace them with an older version
```

```
$ aimd restore notes/plan.md --version 7be03d1
✓ Saved your current version first (c90d2e8)
✓ Restored notes/plan.md from yesterday
✓ Pushed to your private store
```

aimd saves your current version first, so you can always go back. That version is pushed too, even if you never saved it yourself. A file whose present content cannot be saved is not replaced. When you restore a folder, files that are newer than that version stay.

Close the file in your editor first. If an edit comes in during a restore anyway, aimd keeps it and tells you where it is.

| Flag | Description |
|---|---|
| `--version` | The version to restore, from `aimd log` |
| `--yes`, `-y` | Answer yes to every question |

## aimd log

List the saved versions of this project, or of one file or folder.

```
aimd log [<path>]
```

```
$ aimd log notes/plan.md
a41f9c2  2 hours ago   changed
7be03d1  yesterday     added
```

| Flag | Description |
|---|---|
| `--all` | List every project |
| `--limit` | The most versions to list per project, `0` for all (default 20) |
| `--verbose`, `-v` | Also show the machine and the command |

## aimd status

Show what changed since the last save, and what needs attention.

```
aimd status [--all]
```

This changes nothing and does not use the network. What it says about your private repository is as of the last save.

| Flag | Description |
|---|---|
| `--all` | Show every project in one line each, or in full with `-v` |

## aimd service

Save every project on this machine in the background, without a terminal.

```
aimd service start
aimd service stop
aimd service status
```

```
$ aimd service start
✓ aimd saves your projects in the background now, and after every login
  log: /Users/you/Library/Logs/aimd.log
```

It runs [`aimd watch`](#aimd-watch), which says when files are saved. The system starts it at every login, and again if it ends unexpectedly. macOS uses launchd for that, and Linux systemd. Without either, use `aimd watch`.

**Notifications.** The service cannot ask you anything, so a notification says when:

- a file looks like a secret, or several files are gone, and it needs your answer
- something private was renamed, and the project's Git can see it
- the project's Git can see a private file
- another machine has saved something, so nothing is pushed until you decide
- saving has failed for 15 minutes, or nothing could be pushed for a day

Each problem is shown once. A notification names the project, never a file. macOS shows it under the name "Script Editor", because aimd is not an app. Linux needs the program `notify-send`; without it, only the log and `aimd status` tell you.

**Upgrades.** A minute or two after an upgrade of aimd, the service changes to the new version by itself. Before that, the new version has to show that it can work with your store and your projects. If it cannot, the service goes on with the old one and tries again later.

**What was not saved.** `aimd service stop` names the projects whose last changes could not be saved, for example because a file cannot be read. `aimd service status` says so if the service runs, but cannot save anything.

**Passwords.** The service cannot type one. If Git needs one to push, saves stay on this machine until you run `aimd save` in a terminal.

**Protected folders.** macOS may ask whether aimd may read your Documents, Desktop or Downloads folder, if a project is in there. Until you allow it, that project is not saved.

**When to start it again.** The service keeps the `PATH` and the `AIMD_HOME` that you had at `aimd service start`. After changing one of them, run that again. Each `AIMD_HOME` has a service of its own.

**The log.** On macOS, it is kept at about 1 MB, plus one older file. On Linux, it is in the system journal. It can name your private files: on macOS only you can read it, on Linux also the administrators of the computer.

| Flag | Description |
|---|---|
| `--yes`, `-y` | For `start` and `stop`: also replace or remove a service of the same name that aimd did not write |

## aimd watch

Save every project on this machine by itself, as long as the terminal is open. [`aimd service`](#aimd-service) does the same in the background.

```
aimd watch
```

aimd saves every project once on start. After that, it saves a project after a minute without changes, or after ten minutes of constant ones. Several edits in that time become one version.

It never asks. What needs an answer is left out until you run `aimd save` in a terminal, and `aimd status` lists it. Ctrl-C stops it, after saving what is still waiting. If that takes more than 15 seconds, it names the projects that are not saved.

Every 15 minutes, it also looks at all projects, in case the system has missed a change.

## aimd doctor

Check that everything works.

```
aimd doctor [--all]
```

It checks that your private repository can be reached, that Git cannot see your files, that aimd's rules for search are in place, that nothing waits after a restore, that no symlinks of an older aimd are left, and that `aimd service` works if it is on. It changes nothing, and ends with an error if something is marked ✗, so scripts can use it.

| Flag | Description |
|---|---|
| `--all` | Check every project on this machine |

## aimd untrack

Stop saving a file or folder.

```
aimd untrack <path>
```

It stays in the project, and its saved versions stay in the history. Git can see it afterwards, unless it is inside a folder that is still tracked. Check `git status` before `git add .`.

`aimd untrack .` stops saving everything in the project, and asks first. Any `aimd untrack` also saves the other tracked files of the project, like `aimd save`, and pushes them.

| Flag | Description |
|---|---|
| `--yes`, `-y` | Answer yes to every question, also about secrets in files that are still tracked |

## aimd relocate

Tell aimd that a project is in this folder now.

```
aimd relocate [<project>]
```

Run it in the new folder after you moved a project, or on a new machine after cloning it. It does not touch your files. `aimd restore` then puts back those that are missing. In a new clone, aimd does not take a missing file for deleted without asking, until you have restored or answered.

Also run it after `git init` in a folder that was not a Git repository, before `git add`.

aimd supports one copy of each project per machine.

## aimd remove

Stop saving a whole project.

```
aimd remove [<project>]
```

This takes the project out of your private store and forgets it on this machine. Its files stay in the project, and Git can see them afterwards. Saved versions stay in the history of your private repository. Without a connection, the next `aimd save` pushes that, also if no project is left.

| Flag | Description |
|---|---|
| `--yes`, `-y` | Do not ask |

## aimd reset

Undo aimd's changes in every project on this machine.

```
aimd reset [--remote]
```

It takes aimd's lines out of `.git/info/exclude` and `.ignore`, and forgets the projects. All files stay where they are. A project that is not in its folder any more keeps those lines. If `aimd service` runs, it is stopped first.

**Before uninstalling aimd:**

1. Stop `aimd watch` if it runs in a terminal.
2. Run `aimd relocate` in projects you have moved.
3. Run `aimd save --all`, then `aimd status --all`. It must not say that saves are not pushed yet. After a reset, aimd no longer saves these projects.
4. Run `aimd reset`.
5. Delete `~/.aimd` only if you are sure that everything is in your private repository. Otherwise keep a copy.

> **Git can see your private files afterwards.** Check `git status` before `git add .` in those projects.

With `--remote`, it also replaces the `main` branch of your private repository, and the store on this machine, with an empty save. This cannot be undone, so you have to type the address of the repository. `--yes` is not enough.

> **This is no secure deletion.** Other branches and tags in that repository, and the stores of your other machines, keep what they have, and another machine can push it again. Your Git server may also keep old commits for a while. To be rid of everything, delete the repository there, and `~/.aimd` on every machine.

| Flag | Description |
|---|---|
| `--yes`, `-y` | Do not ask. Has no effect on `--remote` |
| `--remote` | Also empty the `main` branch of your private repository |
