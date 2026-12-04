# Project scaffolding

The `init-project` skill copies `.claude/rules/` and `.claude/skills/` from the project's pinned Microbus version
before invoking `geninit` to scaffold the project.

## Codex

A Microbus project is laid out for Claude Code: `CLAUDE.md` files throughout the tree, rules in `.claude/rules/`, and
skills in `.claude/skills/<group>/<skill>/`. Codex reads none of these on its own. It loads `AGENTS.md` files from the
repository root down to the directory it starts in, and discovers repository skills only in `.agents/skills/`.

`geninit` bridges the gap with the same one-line `AGENTS.md` used in the framework root, which points Codex to
`.claude/rules/codex.txt`. That file tells Codex to read the `CLAUDE.md` files of each directory it works in, to list
the skills and choose one by its description, and to start from `microbus.md` for the rules.

The pointer and the guidance are kept apart. `AGENTS.md` belongs to the project: `geninit` prepends its line once and
keeps the rest of the file. `codex.txt` is a rules file, so the `upgrade-microbus` handoff replaces it with every
release, including the handoff of older releases, which copies every file in `.claude/rules/`. A guide in a new
`.codex/` directory would not be installed by those older handoffs, and Codex's `.codex/rules/` holds command-approval
policies, not instructions.

Symlinking `AGENTS.md` to `CLAUDE.md`, or `.agents/skills` to `.claude/skills`, is not an option, because git on
Windows checks a symlink out as a plain text file unless symlinks are enabled. An `AGENTS.md` next to each `CLAUDE.md`
would be loaded only when Codex starts in that directory, which does not justify a second file per microservice.

Each pointer is detected by the instruction it carries, `.claude/rules/` for `CLAUDE.md` and `.claude/rules/codex.txt`
for `AGENTS.md`, not by their shared opening sentence, which a project's own prose may also contain. A project whose
`AGENTS.md` is a symlink to `CLAUDE.md` gets both lines at the top of that one file.
