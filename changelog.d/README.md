# Changelog entries

Each change that a user can notice adds its own small file here, and no line in `CHANGELOG.md`. So two changes never
meet in the same file.

The name is `<ticket>-<topic>.<category>.md`, such as `315-order-reason.fixed.md`. The category is one of `added`,
`changed`, `deprecated`, `removed`, `fixed` and `security`. A change that belongs to two categories adds two files.

The text is what the changelog will show: one list item that starts with `- ` and says what is different for the user.

A plan names the file and not the folder `changelog.d/`, because two plans with the same folder wait for each other.

At a release, `sh scripts/changelog.sh` joins the files into `[Unreleased]` of `CHANGELOG.md`, in the order of their
names, and removes them. This page stays. A file with another category stops the script before it changes anything.
