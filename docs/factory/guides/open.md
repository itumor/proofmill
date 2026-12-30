# Look at a job in Claude Code

A role that works with the harness `claude-code` leaves a transcript: what it was told, what it read and ran, and what it said. You can open it in Claude Code, read it, and go on from there. The program `proofmill` is installed [as the README says](../../../README.md#use-it-for-real). The factory has no recipe for an image with Claude Code, so [you build it yourself](../run/README.md#models).

```bash
proofmill --data ./data open SHOP-12 --terminal
```

The page of the job in the panel shows this line with the right names, ready to copy, but without `--terminal`. Then it opens [Claude Desktop](#in-claude-desktop); add `--terminal` to stay in the terminal. `--role planner` or `--role reviewer` opens another role than the writer.

## Before you type anything

**To open is not to trust.** The transcript holds the text of a ticket and of a repo, and what a model made of them. In the sandbox that could do no harm. What you start in this session runs on your computer with **your** rights, your settings and your login. Read first, and let nothing run that you would not run yourself.

## What the command does

1. It takes `transcripts/<job>/<role>.jsonl` from the data folder.
2. It makes an empty working folder, `open/<job>-<role>/` in the data folder, so that no setting and no hook of a repo starts with the session. To work on the code, clone the branch of the job into it.
3. It puts the conversation where Claude Code looks for the sessions of that folder: `~/.claude/projects/`, or below `CLAUDE_CONFIG_DIR`. **A session that is there already stays as it is**, so you go on where you stopped.
4. It starts `claude --resume` there. Without `--terminal` it is `claude --desktop --resume`, which hands the session to Claude Desktop.

Claude Code has to be on this computer, and you use it with your own account. Proofmill never sees that login.

## In Claude Desktop

`claude --desktop` needs macOS or Windows, a terminal and a login with a Claude account. It refuses to start with `ANTHROPIC_API_KEY` set. For these reasons the panel only shows the command and has no button for it.

Nobody has tried yet whether Claude Desktop takes a session that another computer or a container made. In the terminal it works, tried with Claude Code 2.1.358. If Desktop refuses it, add `--terminal`.

## When it does not work

| It says | Why |
|---|---|
| has no transcript of the writer | another harness than `claude-code`, `limits.transcript_days` is over or `0`, the job was stopped, or the transcript could not be kept. In the last case the records on the page of the job have `transcript.dropped` with the reason, such as a secret in it |
| the path is too long | Claude Code shortens long folder names in a way of its own. Copy the data folder to a shorter path |
| the program claude is not on this computer | install [Claude Code](https://code.claude.com/docs) |

**The factory runs on another machine:** copy the folder `transcripts/<job>/` into an empty folder with the same name, and name the folder above it with `--data`:

```bash
mkdir -p look/transcripts
```

```bash
scp -r factory.example.com:/srv/proofmill/data/transcripts/SHOP-12 look/transcripts/
```

```bash
proofmill --data look open SHOP-12 --terminal
```

## How long it stays

`limits.transcript_days` says how many days the data folder keeps a transcript, 14 by default. `0` keeps none and removes those that are there. A run and an open panel remove the old ones. The copy in `~/.claude` belongs to you, and the factory never removes it.
