# otary: notes for Claude Code

`README.md` is the spec. Read it first. This file has the decisions behind it, the order of work, and what to check. If the two disagree, or if the code needs something the README doesn't say, stop and ask.

## Why this exists

The test bed is [fcuny/os-images](https://github.com/fcuny/os-images): bootc images, built with Podman from Containerfiles. Separate scripts build, seal and test them, and none of these knows how the images depend on each other.

## Rules

- **A wrong skip is the worst bug, because nobody sees it.** When `otary` can't tell, it builds, or it fails.
- Less code wins.
- Keep the Containerfiles. The config has no conditions, loops or templates.
- Don't add code, config or interfaces for a later step.
- Use `gh` for GitHub. Don't create a public repository, push or open a pull request without asking.
- In docs and messages: active voice, short sentences, and no em dashes or en dashes.

## Decisions

| Decision | Reason |
|---|---|
| `plan` comes first | `build`, the SBOM and signing all need to know what an image is made of |
| Read the inputs from the Containerfile | A list kept by hand goes stale, and a missing line is a wrong skip |
| BuildKit's parser | It handles stages, mounts and heredocs, and ours would have its own bugs. Podman has another parser, so a difference between them is possible |
| The config lists the inputs of the tests | Nothing else can tell what a script reads |
| An error for an arg that nobody declares | It's a typo, and the build would only warn |
| Files that git doesn't have are an error | The hash would miss them |
| Each version is read with its own config | The older config is what described the older images |
| Renovate finds new versions | It can update an `ARG` line and open the pull request |

## Details to get right

- **Mounts.** BuildKit's parser says that every `RUN --mount` is a bind mount, until `Expand`.
- **Args.** Podman takes `--build-arg`, then the stage's own default, then the global one. Two stages can have different defaults for the same arg.
- **The copy of git's index keeps its time.** With a newer one, git misses an edit made right after a `git add`.
- **Sparse checkouts.** `git add` needs `--sparse`. Without it, git skips the changes outside the sparse folders.
- **Hashes.** `version` in `internal/plan` is part of each one. Change it when the same input has to give another hash.

## Tests

`TestEveryFile` and `TestEveryInstruction` change one thing at a time in a small repository, and check what notices. When you add a kind of input, add it to that repository first. Then break the code on purpose, and check that a test fails.

Unit tests don't use the network.

## Order of work

Stop after each step, so that Franck can review it.

1. **`plan`.** Done when it agrees with the history of `os-images`.
2. **`build`.** To design.
3. **The SBOM.** To design.
4. **Signing the UKI.** To design.

## Open questions

- How an image that nobody changes gets its security updates.
- Where the results of builds and tests live, and which jobs may write them.
- Whether versions need their own files, or can stay in the `ARG` lines.
- The license. Settle it before the repository is public.
