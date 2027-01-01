# Upgrading from `v0.1.0-alpha.12` or older

Those versions moved your files into `~/.aimd` and left symlinks in your projects. Now your files stay ordinary files in the project. The new version does not read the old store, and refuses the old private repository, so you start with a new one. Your old repository stays as it is.

**Do not run `aimd reset` or `aimd untrack` with the old version.** They put the files back, but also show them to Git, and the next `git add .` would stage them. With the steps below, they stay hidden all the time.

Take all projects that the old `aimd status --all` lists. Old links only work as long as the old `~/.aimd` is in its place.

1. Stop `aimd watch`, and everything else that edits these files, such as AI agents. Keep a copy of the old store:

   ```bash
   cp -Rp ~/.aimd ~/aimd-backup
   ```

2. In **each** project, replace the symlinks with the files they lead to. If you used `--store`, put its folder in place of `/.aimd/store/`:

   ```bash
   cd ~/code/my-project
   find . -name .git -prune -o -type l -lname '*/.aimd/store/*' -print | while IFS= read -r f; do
     cp -RpL "$f" .git/aimd-copy && rm "$f" && mv .git/aimd-copy "$f" || break
   done
   git status --short        # must not show your files
   ```

   The old lines in `.git/info/exclude` still hide the files. Leave them there for now.

3. Move the old store away, upgrade aimd, and set it up with a new, empty, private repository:

   ```bash
   mv ~/.aimd ~/aimd-old
   aimd init git@github.com:you/my-new-context.git
   ```

4. In each project, track the files again, and check the result:

   ```bash
   aimd track CLAUDE.md notes/
   aimd doctor               # also finds links that are left
   ```

5. Only when `aimd doctor` finds no problem, delete the old block from `.git/info/exclude`: the lines from `# >>> aimd managed block` to `# <<< aimd managed block`. Leave the block that starts with `# >>> aimd files`. Then check `git status` once more.

Keep `~/aimd-old` and `~/aimd-backup` until you are sure that nothing is missing.
