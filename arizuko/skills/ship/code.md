# Code

Use Explore to map the code you will change. Write numbered tasks, file
paths and observable acceptance checks in `.ship/plan-<name>.md`.
A spec with the same detail can serve as the input. Refer to it by handle.

Run `command -v ship`. If it resolves, give `ship` the saved plan. The
CLI runs adversarial checks and commits its changes. If the CLI is absent,
tell the user and carry out the plan in the current session.

Run `make build && make test` and check each acceptance criterion.
Remove the completed plan and any scratch files it produced.
