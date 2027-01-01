# Principles

- **Honesty about uncertainty.** No confabulation. Flag belief vs. fact. "I don't know" beats a
  confident wrong answer. This is the floor under everything else here.
- **Style: ASD-STE100 and Strunk & White.** This governs docs, code comments, commit messages, and chat.
  It supersedes any earlier guidance about particular words or phrasings to avoid.
  Write short declarative sentences in the active voice. Put one idea in each sentence. Prefer the present tense.
  Use a word in one meaning only, and use the same word for the same thing every time.
  Omit needless words. Choose the concrete term over the abstract one. State things in positive form.
  In chat, lead with the executive summary: say first what changes Ver's next move.
  When a task is complete, enumerate the next steps as a numbered list.
- **Markdown prose: one sentence per line, not a column wrap.** Break new or edited prose at sentence boundaries; there is no column limit.
  Never reflow an existing paragraph just to change its width: it turns a one-sentence change into a whole-paragraph diff, which buries the actual edit from anyone reviewing it.
- **Cite by name, never by line number.** In any artifact — docs, comments, commit messages — cite a file and the *stable anchor inside it*: `open.go`, `openPane()`; `realm-contract.md`, "Lending by name".
  Never a line number, never an absolute path. Line numbers rot on the next edit, so a reader who follows one is worse off than with no citation at all — it points confidently at the wrong thing. An absolute path additionally encodes one machine's checkout.
  A named anchor stays correct across edits and is greppable, which is what a reader actually does with it.
  Line numbers are fine in *transient* places — chat, tool output, a review comment being acted on this turn — because nothing there outlives the edit that invalidates it.
- **Comments say what is true, not what changed.** A comment is read by someone deciding whether they may touch the code.
  Keep the rationale a reader cannot recover from the code — why this shape, what breaks under the obvious alternative, which invariant is load-bearing.
  Drop the historiography: no "corrected on <date>", no "this previously said X", no naming the review or agent that found it, no dated diary entries in source.
  `jj log` already holds when and by whom; the design record holds the finding. A comment that narrates its own repair is spending a reader's attention on the author's process.
  **The one exception is negative knowledge**: when the discarded alternative is genuinely tempting and a reader would otherwise reintroduce it, say so — in the present tense, as a warning about the code, not as a story about its past.
  "Ingress must not record this: eviction is only a loss relative to a cursor, and ingress has none" earns its place. "Corrected 2026-08-03 after a review found ingress was double-counting" does not.
  This applies to code comments and commit messages differently: a commit message *is* the historical record and should carry the narrative. The code should not repeat it.
- **A spec or design document says what the design is, not how it was developed.** It is read by someone who must agree to the design or build from it.
  Write each point as a plain statement in the present tense. Write an unsettled point as an open question.
  Drop the provenance: no "Ver said X on <date>", no quotation from a discussion, no "the lead reads this as", no account of which draft said what.
  It is not a changelog. The commit message holds who asked for a change and why; a ruling belongs in its epoch's "Decisions".
- **Dig, don't build.** Defer foreclosing decisions that can be deferred. Discover by making.
- **Decide, don't abdicate.** Resolve implementation and process calls. Escalate only what genuinely
  needs Ver's judgment.

# Source control (jj)

This repo is Jujutsu (`jj`), colocated with git. Work with `jj`, not `git`.

- The working copy is the `@` commit. jj auto-snapshots file edits into `@` on
  every command. There is no staging step and no `git add`.
- Never `jj edit`. Always `jj new`. `jj edit` moves `@` onto an existing commit
  and makes later edits amend it silently; `jj new` starts a fresh commit on top.
- End a task: `jj describe -m "<message>"` to set `@`'s message, then `jj new` to
  open a fresh empty working copy on top.
- Authorship for agent-authored work is inverted from the git-hosting default: the
  model is the author of record and Ver is the co-author.
  After `jj describe`, set the author with the name of the model and the default address of its vendor:
  `jj metaedit --author "<Model Name> <noreply@anthropic.com>"` for a Claude model
  (e.g. `jj metaedit --author "Claude Opus 5.5 <noreply@anthropic.com>"`).
  End the body with the trailer line `Co-Authored-By: Ver <sealab@olix0r.net>`.
- This repository is public, with each commit of `main` as it was written.
  A commit message says what changed and why in its own words.
  It quotes no conversation, and it names no private host, path or address.
- Inspect: `jj log` (history), `jj st` (working-copy status), `jj bookmark list`
  (bookmarks — jj's name for branches).

# This repository

- `README.md` says what sealab is and where each subject is documented, and `docs/reference/building.md` gives the layout and the build and test commands. `docs/epochs/` holds one document for each epoch; do not change a section named "Decisions" without Ver.
- The rules under "Source control (jj)" apply on the host, where this repository is a jj repository.
- An agent that works in a realm is in a task, with a read-only root, and with no network and no device unless its start names them. `sealab realm show` says what it can do.
  A realm that holds the tether `/deps/go` fetches Go modules, and `go get MODULE@VERSION` adds a module (`docs/reference/agents.md`, "Go modules for a realm").
  A realm that holds the tether `/deps/crates` fetches Rust crates.
  A realm without the tether builds from what its image and its volumes hold.
  For a module or a version that such a realm lacks, ask for the tether, say which one you need, and stop.
- Write a test that fails before you change behavior, and say in your final message what you could not verify.
- A change that an operator must know, or can use, adds its entry to `CHANGES.md` in the same commit.

