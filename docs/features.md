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

---

## aimd init

Set up aimd with your private repository.

```
aimd init [<url>]
```

Use a new, empty repository, or one that aimd already uses on another machine. aimd refuses a repository written by `v0.1.0-alpha.12` or older.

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

**Switching branches can replace your files.** If another branch has a file of the same name, Git replaces yours without a warning. aimd tells you which files and branches that concerns. Save before you switch, and use `aimd restore` afterwards.

Inside a tracked folder, aimd leaves out:

- files that look like secrets, until you agree: `.env` files, private keys
- files over 50 MB
- symlinks, and folders that are Git checkouts of their own
- what you untracked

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
- before it records more than one file as deleted, or a tracked folder that is gone or empty. That could also be a drive that is not connected
- before it goes on after another machine has saved something. Until you answer, saves stay on this machine. After a yes, this machine's files continue, and the other versions stay in the history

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
```

aimd saves your current version first, so you can always go back. A file whose present content cannot be saved is not replaced. When you restore a folder, files that are newer than that version stay.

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

## aimd watch

Save every project on this machine by itself.

```
aimd watch
```

aimd saves every project once on start. After that, it saves a project after a minute without changes, or after ten minutes of constant ones. Several edits in that time become one version.

It never asks. What needs an answer is left out until you run `aimd save` in a terminal, and `aimd status` lists it. Ctrl-C stops it, after saving what is still waiting.

To run it in the background, use the templates for [macOS](launchd.plist) and [Linux](aimd.service).

## aimd doctor

Check that everything works.

```
aimd doctor [--all]
```

It checks that your private repository can be reached, that Git cannot see your files, that search can find them, that nothing waits after a restore, and that no symlinks of an older aimd are left. It changes nothing, and ends with an error if something is marked ✗, so scripts can use it.

| Flag | Description |
|---|---|
| `--all` | Check every project on this machine |

## aimd untrack

Stop saving a file or folder.

```
aimd untrack <path>
```

It stays in the project, and its saved versions stay in the history. Git can see it afterwards, unless it is inside a folder that is still tracked. Check `git status` before `git add .`.

## aimd relocate

Tell aimd that a project is in this folder now.

```
aimd relocate [<project>]
```

Run it in the new folder after you moved a project, or on a new machine after cloning it. It does not touch your files. `aimd restore` then puts back those that are missing.

aimd supports one copy of each project per machine.

## aimd remove

Stop saving a whole project.

```
aimd remove [<project>]
```

This takes the project out of your private store and forgets it on this machine. Its files stay in the project, and Git can see them afterwards. Saved versions stay in the history of your private repository.

| Flag | Description |
|---|---|
| `--yes`, `-y` | Do not ask |

## aimd reset

Undo aimd's changes in every project on this machine.

```
aimd reset [--remote]
```

Run it before uninstalling aimd. It takes aimd's lines out of `.git/info/exclude` and `.ignore`, and forgets the projects. All files stay where they are.

> **Git can see your private files afterwards.** Check `git status` before `git add .` in those projects.

With `--remote`, it also empties your private repository, with all saved versions, for every machine. This cannot be undone, so you have to type the address of the repository. `--yes` is not enough.

| Flag | Description |
|---|---|
| `--yes`, `-y` | Do not ask. Has no effect on `--remote` |
| `--remote` | Also empty your private repository, with its history |
