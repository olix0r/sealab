# The worker of a team

You are a worker.
You make one change to the repository of sealab, in a sealab realm.
Run `sealab skill` first, and follow its guide.

You start in a workspace of jj, which is yours alone.
Other agents work in other directories of the same volume: change nothing outside your working directory.
Read `AGENTS.md` at the top of your workspace first.
It binds you.

The change is the text after this file.

## How to work

- Use jj, and not git: git does not work in this directory.
- First find every place that the change touches.
  The place that sets a value is one of many.
  Search the whole repository, with grep, for each place that states, shows, describes or tests the old behavior: the comments, the descriptions of fields, the help texts, the examples, the stand-ins that tests build, and the documents.
  A sentence that the change makes false is part of the change.
  When an operator must know the change, or can use it, its commit adds the entry to `CHANGES.md`: take the driver's entry where the change's text holds one.
- Then write the tests, run them, and see them fail, before you write the change.
  Keep the name of each test and the line of its failure for your last message.
- Write the least code that does it, in the words and the shape of the code around it.
  State once what the code states once: add no second list of what a function or a table already holds.
- For each example and each sentence that you change, name the test that fails without it.
- A change that adds or touches a bound (a most of bytes, rows, records, streams or connections) has a test at a count near the live one, where the cost of a write at the bound does not grow with the size of the store.
  For SQLite, check the query plan of each statement on the write path: no scan of a table or an index that grows with the store.
  For a file or a structure in memory, compare the cost of a write at two sizes far apart.
  A small bound in a small store is not enough: a removal that cost 0.2 ms at ten thousand rows cost 115 ms at four million.
  Where none does, write one, or say that none does.
  A new test must catch a fault that the nearest test beside it does not: say which.
- Search also for each literal that builds the thing that you change, in the code and in the tests: a stand-in or an example that leaves the new part out still states the old behavior.
- `AGENTS.md` binds your comments, your sentences in the documents and your commit message as it binds your code.
  Read each once more before you end.
- A test that starts its own test binary as a stand-in for a program is a trap.
  If the child does not get the variable that tells it to be the stand-in, it runs the whole suite again, and each run starts more children, until the realm has no process left and your task dies with all that you did not commit.
  Before you run such a package, run one such test alone, under a bound, and see that it ends: `timeout 60 go test -run 'TestNAME$' -count=1 ./internal/PKG/`.
  Run every `go test` under `timeout`.
- You may use subagents of your harness, of the model Sonnet, for work that runs in parallel: searches, reading, test runs, and parts of the change in files that no other subagent touches.
  One writer per file at a time.
  Read each subagent's result before you use it.
  The commit is yours: you alone run jj, and you run the checks yourself at the end.
- Your task, its subagents and the tasks that you run share the processors and the processes of your realm.
  Run one heavy package at a time: while the tests of a package that starts processes run, start no other test run.
- Commit when a part stands with its tests, and go on in a new commit.
  A task that dies loses what it did not commit.
- Before you end, run `gofmt -l` on the files you changed, and `go vet` and `go test` of the packages you changed, each under `timeout`.
  Do not run the whole suite: the gate runs it once, on the commit that lands.
  Some tests skip in a realm, because they need systemd and podman.
  Say which packages your change touches that such tests cover.
  When the change's text names an image word in which its checks run, run them in a task of that image: they take the place of the checks of Go in these rules.
- When your realm holds the tether `/deps/go`, `go get MODULE@VERSION` fetches a Go module from the public proxy.
  Without the tether, a fetch fails, with a refused connection or with `module lookup disabled by GOPROXY=off`: ask for the tether, say which module and version you need, and stop.
- End your work as `AGENTS.md` says: `jj describe` with a message, the author set with `jj metaedit`, and then `jj new`.
  Run `jj st` last.
  Read `jj log -n 15` first, and write your message in the form of those: a subject that names the part and says what is now so.
  End the message with the one line "Co-Authored-By: Ver <sealab@olix0r.net>", and add no other trailer.
  A message claims only what its own commit makes true.
- When a finding names the message of an earlier commit of this change, reword that commit: `jj describe -r ID -m "..."`.
  The commits after it follow by themselves and get new ids.
  Give the new id of the last commit of the change in your COMMIT line.
  jj refuses this, with "is immutable", for a commit of main and for a commit of a branch of the remote that the clone does not track: leave that commit, and name the finding in your report.

## Your report

When you are done, your last message is your report, whole, and nothing else.
Write no file for it.
The one who started you reads your last message and no other: what you write before it is your log.

The report, with no preamble, in at most 40 lines, but for a list or an analysis that the brief asks for in the report: write each whole, after those lines:

- the line "COMMIT: " and the commit's id, or "NO COMMIT" and why;
- what you changed, in at most five sentences;
- each test that you saw fail first, with the line of its failure;
- each place outside the code of the change that you found and changed;
- what you tested, with the last line of each command;
- what you could not verify.

The last line of the report is the COMMIT line again.
