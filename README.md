# otary

`otary` builds bootc images from Containerfiles, and only the ones that changed.

It gives each image a hash of everything that its build can see: the instructions, the build args, the files that it copies and the images below it. It gives each test suite a hash too. When a hash is the same as before, there is nothing to build or to test.

An otary is an eared seal. It's also a notary who lost a letter.

**Status:** experiment. Only `otary plan` exists. The config and the hashes can still change.

## Quick start

Describe the images in `otary.toml`, at the root of the repository:

```toml
[image.base]
context = "images/base"

[image.web]
context = "images/web"
args = { BASE = "image.base" }

[test.web]
images = ["web"]
files = ["test/web"]
```

Then change something, and ask what it means:

```console
$ otary plan --since main
main to the working tree: 2 files changed, 1 used by no image or test

image.base  build  a3328f9e6da1  BOOTC_VERSION v1.17.5 -> v1.17.7
image.web   build  d85105fac5f5  BOOTC_VERSION v1.17.5 -> v1.17.7 (base)
test.web    run    c3466ffd17a1  BOOTC_VERSION v1.17.5 -> v1.17.7 (base > web)

Changed, but used by no image or test:
  README.md
```

Each line gives the change at the origin, and the images that it came through.

**Read the last list.** A file that matters and shows up there is missing from `otary.toml`.

## `otary plan --since REF`

Compares two versions of the repository. It builds nothing and doesn't change the checkout.

| Flag | Meaning |
|---|---|
| `--since REF` | The commit, branch or tag to compare with. Required. |
| `--head REF` | The version to look at. The default is the working tree, with the changes that you haven't committed. |
| `--unpinned` | Also list what can change without changing a hash. |
| `-C`, `--repo DIR` | A folder in the repository. The default is the current one. |

Each version is read with its own `otary.toml`. If the older one has none, `otary` says so and uses the current config for both.

Both versions have to be in the clone. The files don't have to be on disk:

- **Sparse checkout:** works. The result is the same as with every file.
- **Shallow clone:** fetch the `--since` commit first, with `git fetch --depth 1 origin SHA`. You don't need the rest of the history.
- **Partial clone** (`--filter=blob:none`): works, but git downloads the files that `otary` reads. Otherwise, `otary` uses no network.

## `otary.toml`

### `[image.NAME]`

| Field | Meaning |
|---|---|
| `context` | The folder with the `Containerfile`. Required. |
| `target` | The stage to build. The default is the last one. |
| `args` | Build args. `"image.NAME"` is another image of this file. |
| `contexts` | The files of each `--build-context`, such as `{ keys = ["keys/public.pem"] }`. |
| `release_args` | Args that get another value for each release, such as a version number. **They don't count in the hash.** |

You don't list the files that a build copies. `otary` reads them from the Containerfile.

### `[test.NAME]`

| Field | Meaning |
|---|---|
| `images` | The images that the tests use. |
| `files` | The other files and folders that they need: scripts, test code, the workflow. |

`otary` can't see what a test reads, so this list is yours to keep right.

## What the hash of an image covers

- the instructions of the stages that the build needs, without the comments
- the value of each arg that they declare
- the content and the mode of each file that they copy or mount
- the hash of each image that they start from or copy from

When `otary` can't tell what a build reads, it assumes more, not less:

- A `COPY` with a pattern or a variable counts as the whole context.
- A `COPY` through a symbolic link does too.
- `.containerignore` isn't applied. The files that it leaves out still count.

It stops with an error when:

- an arg has no value, or the config sets one that no `ARG` declares
- a `COPY` needs a file that git doesn't have, such as the output of an earlier step
- the Containerfile uses `ONBUILD`

## What it doesn't cover

**A hash can't see what a build downloads.** `apt-get install` gives other packages next week, with the same hash. An image that nobody changes then never gets its security updates. `otary` has no answer to that yet: build everything from time to time.

`--unpinned` lists the image tags and the `ADD` downloads that can change. It doesn't look inside `RUN`.

A hash doesn't include the architecture. Keep the results of each one apart.

## Next

`otary` should also build the images, write their SBOM (software bill of materials) and sign their UKI (unified kernel image).

## License

[MIT](LICENSE)
