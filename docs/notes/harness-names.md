# A harness is a name of the binary

This note proposes one form for a task in the image of the agents: a task names the program that it runs, and `claude`, `codex` and `agy` are names of the binary `sealab`.
Nothing of it is built.

## Outcomes

- One image runs a plain command and an agent. `sealab task run dev -- go test ./...` runs the tests, and `sealab task run dev -- claude 'run the tests'` starts an agent that runs them.
- A task names the program that it runs, in the image of the agents as in the image `base`. Nothing stands between the task and its program but the proxy.
- An image that adds the tools of a project to the image of the agents serves both uses, with no second image and no second word.
- One binary is the front of each harness. A further harness is one entry of a table and one link, and Go tests hold its front.
- An agent that gives the wrong form reads an error that names the form that works.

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

**The arguments.** With one argument that is no flag, the argument is the task, and the front gives the defaults of sealab.
With any other arguments, the front starts the program of the vendor with them unchanged, and adds nothing: `claude --version` is the vendor's.

**The images.** The image `base` stays as it is: it is the image of the agents without the harnesses.
`sealab.lib.shellImage` makes one image, with the same entry point.
The image of the agents keeps the skill.

**The texts.** The guide of `sealab skill`, the documents and the scripts of a team give the new form: `sealab task run agent -- claude 'its task'`.

## What it does not change

- The proxy knows no program. The fronts are a package of their own, and the proxy imports nothing of it.
- What a harness reaches is its realm's service, through the address of its kind.
- The variables of a harness, the directory of its sessions and the system prompt keep their meaning.
- `sealab-agy-login` stays a script: it is a part of the service, not a front of a task.

## Parts

1. The front in the binary, with the table and the three names, and Go tests with a stand-in harness that take the place of the tests of the scripts.
2. The image: the links, the programs of the vendors off the path, the proxy as the entry point; the launcher and the three scripts go. The build of Nix follows.
3. The guide, the documents, and each script and test that starts an agent.

The three land as one change, because a tree with the old entry point and the new guide starts no agent.

## Open

- Does a realm keep the words `claude` and `codex` for the image? `sealab task run claude -- claude 'its task'` says the name twice. One word `agent` for the image says it once, and each realm that holds `claude` today changes its word.
- A caller that gives a flag and a task, such as `claude --model NAME 'its task'`, gets the vendor's program with no default of sealab. Is that the rule, or does the front take a few flags of its own?
