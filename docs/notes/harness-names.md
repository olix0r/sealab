# A harness is a name of the binary

This note proposes one form for a task in the image of the agents: a task names the program that it runs, and `claude`, `codex` and `agy` are names of the binary `sealab`.
Part 1 of "Parts", the front in the binary, is built.

## Outcomes

- One image runs a plain command and an agent. `sealab task run dev -- go test ./...` runs the tests, and `sealab task run dev -- claude 'run the tests'` starts an agent that runs them.
- A task names the program that it runs, in the image of the agents as in the image `base`. Nothing stands between the task and its program but the proxy.
- An image that adds the tools of a project to the image of the agents serves both uses, with no second image and no second word.
- One binary is the front of each harness. A further harness is one entry of a table and one link, and Go tests hold its front.
- An agent that gives the wrong form reads an error that names the form that works.
- A task of the old form, `sealab task run claude -- 'its task'`, reads an error that names the new form.

## What is so today

The image of the agents starts a launcher, `sealab-agent HARNESS TASK`, and the launcher starts the proxy with the kind that the harness needs.
A tag of the image, such as `claude`, gives the harness as the first argument, so a task of that tag takes the task alone.
A task of the image runs no plain command.
An image that holds the tools of a project, as `sealab.lib.shellImage` makes one, has the entry point of the tag `claude`, so its tools serve an agent alone.

With a command in place of the task, the launcher answers `usage: sealab-agent HARNESS TASK`, also in an image whose tag gives the harness.
A caller that follows the message gives the harness a second time, and fails again.

Each harness has a shell script, `sealab-claude`, `sealab-codex` and `sealab-agy`.
A script checks its variables, starts the harness headless with the flags of sealab, and runs `jq` beside it, which writes one line for each step to the log and the final message to standard output.
The script stays a process between the proxy and the harness, with a FIFO, because a filter that it left behind would end before the last message.

## The proposal

**One entry point.** The entry point of the image of the agents is `sealab-proxy --`, as in the image `base`.
The launcher goes, and so do the tags that give a harness.
The proxy serves the address of each kind that its realm holds, with no word about a harness: that is so today.

**Three names.** In the image, `claude`, `codex` and `agy` on the path are links to the binary `sealab`, as `sealab-proxy` and `git-remote-sealab` are.
`main` switches on the name of the program.
Under such a name the binary is the front of that harness.
The program of the vendor stands in a directory of the image that is not on the path.

**The front.** A table has one entry for each harness: its kind, the path of its program, its flags, its variables and their checks, and how a line of its events gives a line of the log or the final message.
The front does what the three scripts do:

- It ends with an error when the proxy does not serve its kind, and the error names the service that the realm lacks.
- It starts the harness headless with the flags and the system prompt of sealab, and passes each signal on.
- It reads the events of the harness itself, writes one line for each step to standard error, and writes the final message alone to standard output. It needs no FIFO and no `jq`.
- It ends with the status of the harness.

**The inbox.** The front of a harness that can read a message during its work serves the inbox of the task, and today that is `claude` alone.
With a task, and with the directory of servers in its task, the front serves the name of the inbox and the local address of `Take` before it starts the harness, and it gives the harness the two hooks.
It serves no inbox when the local address is there already, as under a proxy that serves one.
The command of a hook is a name of the binary, in place of a script.
At its end the front waits for the end of the inbox, so that the line about unread messages is written.
The fronts of `codex` and `agy` serve no inbox: a queue that nobody reads takes a message and loses it.
The proxy then knows nothing of an inbox, and its flag `--inbox` goes with the launcher that gives it.

**The arguments.** With one argument that does not start with `-`, the argument is the task, and the front gives the defaults of sealab.
With `--` and one argument after it, that argument is the task, whatever its first character.
With any other arguments, the front starts the program of the vendor with them unchanged, and adds nothing: `claude --version` is the vendor's.

**The images.** The image `base` stays as it is: it is the image of the agents without the harnesses.
`sealab.lib.shellImage` makes one image, with the same entry point.
The image of the agents keeps the skill.

**The word.** A realm has one word for the image of the agents, `agent`, and the words `claude` and `codex` go.
A word that named the harness would say it twice: `sealab task run claude -- claude 'its task'`.

**The old form.** After the change, a task of the old form gives the proxy a task where a program stands.
The proxy says that its first argument is no program of the image, and that the first argument of a task names the program that it runs.
The message names no harness, so the proxy still knows none.

**The texts.** The guide of `sealab skill`, the documents and the scripts of a team give the new form: `sealab task run agent -- claude 'its task'`.

## What it does not change

- The proxy knows no program, and after part 2 no inbox. The fronts are a package of their own, and the proxy imports nothing of it.
- What a harness reaches is its realm's service, through the address of its kind.
- The variables of a harness, the directory of its sessions and the system prompt keep their meaning.
- `sealab-agy-login` stays a script: it is a part of the service, not a front of a task.

## Parts

1. The front in the binary, with the table and the three names, and Go tests with a stand-in harness that take the place of the tests of the scripts.
2. The image: the links, the programs of the vendors off the path, the proxy as the entry point; the launcher and the three scripts go. The build of Nix follows.
3. The guide, the documents, and each script and test that starts an agent.

Part 1 lands alone: nothing calls the three names until an image links them.
In part 1 the code of the inbox moves to a package of its own, which the proxy and the front both use, and the proxy keeps its flag.
In part 2 the flag goes with the launcher.
Parts 2 and 3 land as one change, because a tree with the old entry point and the new guide starts no agent.
At the install of that change, each realm that holds the word `claude` or `codex` takes the word `agent`, and each caller gives the new form.
