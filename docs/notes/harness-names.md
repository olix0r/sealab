# A harness is a name of the binary

This note is built.
It gives one form for a task in the image of the agents: a task names the program that it runs, and `claude`, `codex` and `agy` are names of the binary `sealab`.
`docs/reference/agents.md`, "The agent image" and "The fronts", describes what runs.

## Outcomes

- One image runs a plain command and an agent. `sealab task run dev -- go test ./...` runs the tests, and `sealab task run dev -- claude 'run the tests'` starts an agent that runs them.
- A task names the program that it runs, in the image of the agents as in the image `base`. Nothing stands between the task and its program but the proxy.
- An image that adds the tools of a project to the image of the agents serves both uses, with no second image and no second word.
- One binary is the front of each harness. A further harness is one entry of a table and one link, and Go tests hold its front.
- An agent that gives the wrong form reads an error that names the form that works.
- A task with no program before its text, such as `sealab task run agent -- 'its task'`, reads an error that says what the first argument of a task is.

## The design

**One entry point.** The entry point of the image of the agents is `sealab-proxy --`, as in the image `base`.
No launcher stands before the proxy, and no tag of the image gives a harness.
The proxy serves the address of each kind that its realm holds, with no word about a harness.

**Three names.** In the image, `claude`, `codex` and `agy` on the path are links to the binary `sealab`, as `sealab-proxy` and `git-remote-sealab` are.
`main` switches on the name of the program.
Under such a name the binary is the front of that harness.
The program of the vendor stands in a directory of the image that is not on the path.

**The front.** A table has one entry for each harness: its kind, the path of its program, its flags, its variables and their checks, and how a line of its events gives a line of the log or the final message.
The front does this:

- It ends with an error when the proxy does not serve its kind, and the error names the service that the realm lacks.
- It starts the harness headless with the flags and the system prompt of sealab, and passes each signal on.
- It reads the events of the harness, writes one line for each step to standard error, and writes the final message alone to standard output. It needs no FIFO and no `jq`.
- It ends with the status of the harness.

**The inbox.** The front of a harness that can read a message during its work serves the inbox of the task, and today that is `claude` alone.
With a task, and with the directory of servers in its task, the front serves the name of the inbox and the local address of `Take` before it starts the harness, and it gives the harness the two hooks.
When the local address is there already, as when the harness of an agent starts another, the front serves no inbox and gives no hooks.
The command of a hook is a name of the binary.
At its end the front waits for the end of the inbox, so that the line about unread messages is written.
The fronts of `codex` and `agy` serve no inbox: a queue that nobody reads takes a message and loses it.
The proxy knows nothing of an inbox.

**The arguments.** With one argument that does not start with `-`, the argument is the task, and the front gives the defaults of sealab.
With `--` and one argument after it, that argument is the task, whatever its first character.
With any other arguments, the front starts the program of the vendor with them unchanged, and adds nothing: `claude --version` is the vendor's.

**The images.** The image `base` stays as it is: it is the image of the agents without the harnesses.
`sealab.lib.shellImage` makes one image, with the same entry point.
The image of the agents keeps the skill.

**The word.** A realm has one word for the image of the agents, `agent`, and no word for a harness.
A word that named the harness would say it twice: `sealab task run claude -- claude 'its task'`.

**A task with no program.** It gives the proxy a task where a program stands.
The proxy says that its first argument is no program of the image, and that the first argument of a task names the program that it runs.
The message names no harness, so the proxy still knows none.

**The texts.** The guide of `sealab skill`, the documents and the scripts of a team give the new form: `sealab task run agent -- claude 'its task'`.

## What holds beside it

- The proxy knows no program and no inbox. The fronts are a package of their own, and the proxy imports nothing of it.
- What a harness reaches is its realm's service, through the address of its kind.
- A maker changes a harness by its variables, with `--env`.
- `sealab-agy-login` stays a script: it is a part of the service, not a front of a task.
