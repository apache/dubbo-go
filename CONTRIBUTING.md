# Contributing

## Branches

Open pull requests against `develop`. New features and bug fixes land there, and maintainers sync `main` from `develop` before a release.

Release branches, such as `release-3.3`, take bug fixes only. A pull request to a release branch is a backport.

## Before you open a pull request

Run these from the repository root:

```shell
make fmt   # CI fails when this changes any Go file
make lint
make test
```

CI also runs `make test-race`, the integration tests and a check on the cost of a Triple unary call.

## Title

Use a [Conventional Commits](https://www.conventionalcommits.org/) title, with an optional scope:

```
<type>(<scope>): one line summary
```

For example, `fix(triple): honor the graceful shutdown flag in response trailers`.

| Type | Use for |
| --- | --- |
| `feat` | a new feature |
| `fix` | a bug fix |
| `perf` | a performance improvement |
| `refactor` | a change that neither fixes a bug nor adds a feature |
| `test` | new or corrected tests |
| `docs` | documentation only |
| `ci` | CI configuration |
| `build` | the build system or dependencies |
| `chore` | other changes that touch neither source nor tests |
| `revert` | a revert of an earlier commit |

Prefix backport titles with the target branch, for example `[3.3] fix(triple): ...`.

## Description

Link the issue the pull request resolves:

```
Fixes #1234
```

Sign off your commits with `git commit -s`.

## What reviewers check

- Every new goroutine has an exit path: a canceled context, a closed channel, or a stop call.
- Maps and slices shared between goroutines are guarded. A struct that holds a lock is never copied.
- No I/O or remote call runs while a lock is held.
- Network and RPC calls take the caller's `ctx` and honor its cancellation and deadline.
- Errors are returned, not dropped, and are wrapped with `%w`.
- A function that returns an interface never returns a typed nil pointer as a non-nil error or value.
- Entry points that run user code, such as protocol decoding, filters and callbacks, recover from panics. Internal code does not use `recover` to hide bugs.
- Extension registration (protocols, routers, load balancers, registries, filters) is idempotent and safe to run from `init()`.
- Exported functions, interfaces, struct fields and configuration keys stay compatible. A breaking change is deprecated first and documented with a migration path.
- A new method on an interface that users implement, such as `Filter` or `Router`, is checked against existing implementations.
- A changed default is called out in the pull request so that the CHANGELOG lists it.
- A bug fix comes with a test, and a concurrency fix with a test that fails under `-race` without it.
- Content from a configuration center, such as routing rules and scripts, is validated before use.
- TLS settings keep certificate verification on.
- No credentials or tokens outside tests. Logs go through the dubbo-go logger and carry no secrets, personal data or attachments.

## AI coding agents

A repository onboarding skill lives at `.agents/skills/dubbogo-onboarding/SKILL.md`, in the [Agent Skills format](https://agentskills.io/specification). Codex, Cursor, GitHub Copilot, Gemini CLI and other clients discover `.agents/skills/` without extra setup. Other tools can load the file directly.

The skill is a map of the repository and its validation commands. When it disagrees with the source tree, the source tree wins. Update it when Makefile targets, the module layout or the extension registration APIs change.
