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
| An error for an arg that the build doesn't use | It's a typo, or a missing `ARG` after the `FROM`. The build would go on with an empty value |
| Files that git doesn't have are an error | The hash would miss them |
| Each version is read with its own config | The older config is what described the older images |
| Every dependency has a pin | It's a principle, not a convenience. Renovate could update some versions in a Containerfile, but scripts and several images need the same ones |
| One JSON file per pin | Two updates don't conflict, and `git log` on the file is its history |
| Renovate updates the pins, and `add` needs the version | Renovate already knows how to order tags, and it opens the pull requests. So `otary` has no `bump`, and no rules to order versions |
| A pin has no value that `otary` can work out | Renovate only updates the tag and the digest. A copy of the version or a URL goes stale |
| `otary.toml` maps each field of a pin to an arg | `plan` can then tell which images an update affects |
| Only the values count in a hash, not the JSON file | A change to `versioning` or `accepted_move` doesn't change what a build does |
| A tag without its commit, digest or checksum is an error | An accepted move changes only those, so the image would get a wrong skip |
| A moved tag is an error, accepted in the pin itself | Renovate proposes it like any other update. A flag would have to stay in the CI, or fail again after the merge |
| `build` comes right after the pins, with no `export` command | The scripts call `podman build` themselves. `export` would only live until `build` replaces them |
| Podman only gets the files that the hash covers, from git | `podman build` reads the folder on disk. An ignored file went into an image, and `plan` said `skip` |
| `build` uses `--no-cache` | Buildah can reuse a layer with the old value of an arg, when no later `RUN` of the stage uses it. The old image would get the new hash. The bug is [podman-container-tools/buildah#5501](https://github.com/podman-container-tools/buildah/issues/5501) |
| Images stay in Podman's storage, with the hash as their tag | With a registry, an image that nobody changes would never get its security updates. The snapshot pins fix that, so they come first |
| Only the default of a release arg counts in the hash | `build` uses the default. A release image has another value, so it never gets a hash as its tag |
| `build` refuses a file that git converts | Its blob isn't what a checkout has. A filter needs the setup of the machine, so its output isn't in the hash |
| `build` looks for `ONBUILD` in the history of the base images | They copy files that the hash can't cover. `podman image inspect` doesn't show the field, and `plan` doesn't use Podman |
| Renovate updates the date of a snapshot, from Debian's list | It's the same pull request as the image, and `otary` needs no job of its own. The date in the tag of the image would be simpler, but security fixes would wait for the next image: up to 61 days for Ubuntu 24.04 |
| A snapshot's date in the future is an error | Both servers answer it with today's packages, so the hash would stay the same while the packages change |
| `otary` doesn't write the apt config | It would have to change what the Containerfile does. The README says how |
| `build` checks the architecture of the base images, and passes `--platform` | Podman uses the copy that it has, for any architecture, and only warns. The flag alone is worse: an image for amd64 only gives x86_64 files with the label `arm64` |
| The architecture isn't in the hash | `plan` gives the same hashes everywhere. `build` looks at the image itself before it skips it |
| `sbom` runs Syft, and adds the pins | Syft finds every Debian package of `os-images`, but not bootc: a compiled program doesn't say what it is. The pins have its commit |
| The pins are build dependencies in the SBOM | `otary` can't tell which ones end up in the image |
| `sbom` is a command of its own, for any image that Podman has | `build` skips images, and `scripts/bootc/seal` adds packages after it. The SBOM has to be of the image that gets published |
| Syft runs as a pinned image, without a network | It's a big library with many dependencies, and it reads what we don't trust |
| The SBOM has the image ID, not a digest | Syft gives the digest of the archive that it reads. No registry has that one |
| An image that needs a secret is an error | The hash can't cover the value of a secret. A skip could give an image signed with the old key |

## Details to get right

- **Mounts.** BuildKit's parser says that every `RUN --mount` is a bind mount, until `Expand`.
- **Args.** Podman takes `--build-arg`, then the stage's own default, then the global one. Two stages can have different defaults for the same arg, and so can two `ARG` lines of one stage. Podman ignores the default of its own args, such as `TARGETARCH`.
- **`COPY --from=$ARG`,** where the arg names a stage, crashes Podman 6.1.4. `otary` accepts it. Don't put it in `TestRealPodman`.
- **The copy of git's index keeps its time.** With a newer one, git misses an edit made right after a `git add`.
- **Sparse checkouts.** `git add` needs `--sparse`. Without it, git skips the changes outside the sparse folders.
- **Annotated tags.** `git ls-remote --tags` prints two lines for them. The commit is on the one that ends in `^{}`. For bootc v1.17.7, that's `27de8cf007d639078b806018288026ddb8175476`. `f6d7e22a4acae22e4b77a28197f74f5e461c54bc` is the tag object.
- **Image digests.** Pin the digest of the index, so that one pin works for every architecture.
- **The files of the pins.** Two-space indentation, a fixed field order and a newline at the end. Reject unknown fields.
- **GitHub tokens.** Never print one, and only send it to the GitHub API. `otary` takes the checksums from the API, so it never follows the redirect of a download.
- **The Renovate config in the README** is tested with Renovate 45.53.0: the validator accepts it, and git, image and snapshot pins find their updates. The schedule isn't tested, because a local run ignores it. Finding the update of a release pin isn't tested, because it needs a token. Neither is a real pull request.
- **A new tag with an old checksum** is an error in a release pin. Renovate keeps the checksum when the new release lacks the file. `accepted_move` accepts it, for a file that is the same in both.
- **Hashes.** `version` in `internal/plan` is part of each one. Change it when the same input has to give another hash, such as when `build` gives other flags to Podman.
- **Hash tags** have 12 digits. That's enough against accidents, but someone could make two inputs with the same 12. Use the whole hash in a registry.
- **Podman on a Mac** is a client for its VM, and it silently drops `--no-hostname`. Seen with client 6.2.1 and server 6.1.4. The base image of `os-images` only builds on Linux. Tested on Ubuntu 26.04 with Podman 5.7.0.
- **What Podman gets.** `Recipe` in `internal/plan` comes from the same place as the hash. When a build needs something new, add it to both.

## Tests

`TestEveryFile` and `TestEveryInstruction` change one thing at a time in a small repository, and check what notices. When you add a kind of input, add it to that repository first. Then break the code on purpose, and check that a test fails.

Unit tests don't use the network. They use a git repository in a temporary folder, an in-memory registry, a fake GitHub and a fake Podman.

`make test-podman` builds small images with the real Podman, from empty ones. CI runs it too. The fake one can't show what Podman does with its cache.

## Order of work

Stop after each step, so that Franck can review it.

1. **`plan`.** Done.
2. **`pin`.** Done. `init`, `add`, `list` and `remove` for git, image and release pins, and the pins in `plan`.
3. **`build`.** Done. It builds images with Podman, with their pins and their parents.
4. **The pins of `os-images`,** with the changes to its CI. Done.
5. **Snapshot pins.** Done, in `otary` and `os-images`.
6. **The SBOM.** Done in `otary`. Next, use it in `os-images`, with `cargo auditable` for bootc.
7. **Signing the UKI.** To design.

## Open questions

- Which registry keeps the images and the results of the tests, and which jobs may write to it.
