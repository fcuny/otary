# otary

`otary` builds bootc images from Containerfiles, and only the ones that changed.

It gives each image a hash of everything that its build can see: the instructions, the build args, the files that it copies and the images below it. It gives each test suite a hash too. When a hash is the same as before, there is nothing to build or to test.

An otary is an eared seal. It's also a notary who lost a letter.

**Status:** experiment. `otary plan`, `otary build`, `otary sbom` and `otary pin` exist. The config and the hashes can still change.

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

Then build an image, and the ones that it needs:

```console
$ otary build web
image.base  built  a3328f9e6da1  localhost/otary/base:a3328f9e6da1
image.web   built  d85105fac5f5  localhost/otary/web:d85105fac5f5
```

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

## `otary build NAME...`

Builds images from the working tree with [Podman](https://podman.io), after the images that they need. It skips an image that Podman already has with the same hash, and then doesn't look at the images below it.

```console
$ otary build web
image.base  skip   a3328f9e6da1  localhost/otary/base:a3328f9e6da1
image.web   built  5e0c1d9a7b42  localhost/otary/web:5e0c1d9a7b42
```

The last column is the name of the image in Podman. These lines go to stdout, and the output of Podman goes to stderr.

| Flag | Meaning |
|---|---|
| `--release-arg NAME=VALUE` | The value of one of the image's `release_args`. Repeat it for several. |
| `--tag NAME` | The name of the release image. |
| `-C`, `--repo DIR` | A folder in the repository. The default is the current one. |

### What Podman gets

**Only what the hash covers.** `otary` copies those files from git to a temporary folder, and builds from there. So a file that git ignores, such as a key next to the Containerfile, never gets into an image. If `otary` misses a file, the build fails.

- The modes are the ones that git has: 755 for a file that is executable, 644 for the others, and 755 for folders.
- The args are the ones of `otary.toml`, with the values of the pins. An arg that is another image gets the name of that image in Podman.
- **`otary` always uses `--no-cache`,** so Podman runs every step of an image that changed. It has [a bug](https://github.com/containers/buildah/issues/5501) that can reuse a layer with the old value of an arg. That would store the old image under the new hash. If a step takes long, put it in an image of its own, as a stage with a `target`.
- `otary` always uses `--no-hostname` and `--no-hosts`. Otherwise, Podman mounts its own `/etc/hostname` and `/etc/hosts`, and a Containerfile can't remove them.

**On a Mac, some images don't build.** Podman 6.2 loses `--no-hostname` on the way to its VM, so a step that removes `/etc/hostname` fails with "Device or resource busy". Build these images on Linux.

### Architecture

`otary` builds for the architecture of the machine that Podman runs on.

- **A base image has to exist for it.** If Podman has another copy, `otary` pulls the right one. If the image only has another architecture, `build` stops. Podman would build from it, and only print a warning.
- **It builds again when Podman has the image for another architecture,** because the hash doesn't cover the architecture.
- A stage can use an image for another architecture, with `FROM --platform=linux/amd64 IMAGE`. The last stage can't, because Podman would give the result the wrong label.
- `otary` doesn't check an image that only a `COPY --from=IMAGE` or a mount names. Podman uses it for any architecture if it only has one. Give it a `FROM` of its own, so that `otary` checks it.

### Release images

A version number changes for each release, and the rest of the image doesn't. List such an arg in `release_args`, and give its value when you build:

```console
$ otary build web --release-arg IMAGE_VERSION=7 --tag ghcr.io/example/web:v7
image.base  skip   a3328f9e6da1  localhost/otary/base:a3328f9e6da1
image.web   built  5e0c1d9a7b42  ghcr.io/example/web:v7
```

- The two flags go together, and with one image.
- `--tag` takes the name of an image, not a transport such as `dir:`. Podman adds `localhost/` to a name without a registry.
- An arg that you don't give keeps its default. **Without a default, it's an error,** and in a usual build too. If the arg can be empty, say so in the Containerfile, with `ARG NAME=`.
- `otary` always builds a release image, because its hash doesn't cover the value. **It runs every step again,** so `apt-get install` can give it newer packages than the image that you tested has.
- The images below it are the usual ones, with the defaults of their own release args.

### When `build` stops

- **An image needs a secret,** with `RUN --mount=type=secret` or `type=ssh`. The hash can't cover the value of a secret. After you change a key, a skip could give you an image signed with the old one.
- **An image starts from one with `ONBUILD`,** because `otary` can't tell which files it copies. `plan` can't see this. `build` finds it in the history of the image that a `FROM` names, and pulls that image first if Podman doesn't have it. The history keeps these lines, so an image that was built on one with `ONBUILD` is an error too.
- **An image starts from one for another architecture.** See [Architecture](#architecture).
- A file is in a submodule, because `otary` only has a reference to it.
- git converts a file, with `filter` (Git LFS, git-crypt), `ident`, `working-tree-encoding` or `eol=crlf` in `.gitattributes`. What git stores isn't what you see on disk.
- Podman fails. The images that are already built stay.

### What it doesn't do

- **It doesn't push, and doesn't look in a registry.** A new CI runner has no images, so it builds them all. You can keep them in the CI's cache with `podman save`, and use their hash in the key.
- **It doesn't get newer packages.** A skip gives you the packages of the first build. To get newer ones, first remove the image from Podman, and the ones below it.

## `otary sbom NAME`

Writes the SBOM (software bill of materials) of an image to stdout, in SPDX 2.3 JSON. Tools such as Grype read it.

```console
$ otary sbom web > web.spdx.json
$ otary sbom web --image ghcr.io/example/web:v7 > web.spdx.json
```

| Flag | Meaning |
|---|---|
| `--image REF` | The image to look at. The default is the one that `otary build` makes from the working tree. |
| `-C`, `--repo DIR` | A folder in the repository. The default is the current one. |

Podman has to have the image. `otary` doesn't build it or pull it. It can be for another architecture.

**Use the image that you publish.** If another tool changes the image after `otary build`, such as one that signs it, give the last one with `--image`.

**`otary` can't tell whether `--image` comes from this checkout.** It takes the pins from the working tree. Build the image and write its SBOM from the same commit.

### What it has

- **What [Syft](https://github.com/anchore/syft) finds in the image:** the packages of the distribution, and the programs that say what they are made of. It leaves out the kernel modules, because there are more than a thousand, and keeps the kernel.
- **The pins** of the image and of the images below it, with their exact version. Syft can't find a program that was compiled and copied in, such as bootc.

A pin is there as a build dependency (`BUILD_DEPENDENCY_OF`), because `otary` can't tell what ends up in the image. A compiler doesn't, and bootc does. `otary` doesn't add a dependency without a pin.

The version of the image is its ID in Podman. That's the digest of its config, and it stays the same when you push the image. The digest in a registry only exists after the push.

Two SBOMs of the same image differ, because each has its time and its own ID.

### The scanner

Syft is a pin too, and `otary` runs it with Podman, without a network. Add it, and name it in `otary.toml`:

```console
$ otary pin add syft --image ghcr.io/anchore/syft:v1.58.0
```

```toml
[sbom]
syft = "pin.syft.ref"
```

An update of Syft doesn't change the hash of any image.

### Publishing it

`otary` doesn't push the SBOM or sign it. Tools such as [actions/attest](https://github.com/actions/attest), `cosign` and `oras` do, after you push the image. Give them the digest of the image in the registry, not its tag.

## `otary.toml`

### `[sbom]`

| Field | Meaning |
|---|---|
| `syft` | The [scanner](#the-scanner), as `"pin.NAME.ref"`. Only `otary sbom` needs it. |

### `[image.NAME]`

| Field | Meaning |
|---|---|
| `context` | The folder with the `Containerfile`. Required. |
| `target` | The stage to build. The default is the last one. |
| `args` | Build args. `"image.NAME"` is another image of this file, and `"pin.NAME.FIELD"` is a value of a [pin](#pins). |
| `contexts` | The files of each `--build-context`, such as `{ keys = ["keys/public.pem"] }`. A file goes at the top of the context, and so does what a folder has in it. |
| `release_args` | Args that get another value for each [release](#release-images), such as a version number. **Only their default counts in the hash.** |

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
- the content and the mode of each file that they copy or mount, and its place in a named context
- the hash of each image that they start from or copy from

When `otary` can't tell what a build reads, it assumes more, not less:

- A `COPY` with a pattern or a variable counts as the whole context.
- A `COPY` through a symbolic link does too.
- `.containerignore` isn't applied. The files that it leaves out still count.

It stops with an error when:

- an arg has no value, except a release arg
- the config sets an arg that the build doesn't use. An `ARG` before the first `FROM` only counts in the `FROM` lines, until a stage declares it too
- an arg is in both `args` and `release_args`
- a `FROM` or a `COPY --from` depends on a release arg, or on an arg that Podman sets, such as `TARGETARCH`. Podman ignores the default of the second kind
- a named context has two files with the same name
- a `COPY` needs a file that git doesn't have, such as the output of an earlier step
- the Containerfile uses `ONBUILD`

## What it doesn't cover

**A hash can't see what a build downloads.** `apt-get install` gives other packages next week, with the same hash. An image that nobody changes then never gets its security updates. Pin the date of the packages with a [package snapshot](#package-snapshots), or build everything from time to time.

`--unpinned` lists the image tags and the `ADD` downloads that can change. It doesn't look inside `RUN`.

A hash doesn't include the architecture. Keep the results of each one apart.

## Pins

A pin is a small JSON file that says exactly which version of a dependency you use. Every dependency gets one, and it's the only place with that version. `otary` writes the first version of the file, and [Renovate](https://docs.renovatebot.com) updates it. `otary plan` then says which images the update affects.

### `otary pin init`

Adds the folder for the pins to `otary.toml`, and creates that file if there is none:

```toml
[pin]
path = "pins"
```

It also prints the [config for Renovate](#updates-with-renovate). It fails if `otary.toml` already has a `[pin]` section.

Like `plan`, every `pin` command takes `-C` or `--repo DIR`.

### `otary pin add NAME`

Finds the commit, the digest or the checksum of the version that you give, and writes `NAME.json`. It fails if the file exists.

```console
$ otary pin add bootc --git https://github.com/bootc-dev/bootc --tag v1.17.5
bootc  v1.17.5  ddac66f78d36
$ otary pin add debian --image docker.io/library/debian:forky
debian  forky  d284dd278f6a
$ otary pin add caddy --release caddyserver/caddy --tag v2.11.9 \
    --file amd64=caddy_2.11.9_linux_amd64.deb
caddy  v2.11.9  bbea4aeaadc8
$ otary pin add debian-packages --snapshot https://snapshot.debian.org/archive/debian --date 20261225T202854Z
debian-packages  20261225T202854Z  snapshot
```

| Flag | Meaning |
|---|---|
| `--git URL` | A git repository. Needs `--tag`. |
| `--image REF` | A container image, with its registry and its tag. |
| `--release OWNER/REPO` | Files of a GitHub release. Needs `--tag` and `--file`. |
| `--file ARCH=NAME` | The file for an architecture. Repeat it for several. |
| `--snapshot URL` | The packages of a distribution on a date. Needs `--date`. |
| `--date DATE` | The date in UTC, such as `20261225T202854Z`. |

You always give the version. `otary` doesn't look for the latest one: that's Renovate's job.

Names use lowercase letters, digits and hyphens, and start with a letter.

`otary` uses the credentials that you already have:

- **git:** it runs `git`, so your SSH keys and credential helpers work.
- **Registries:** your Docker or Podman login.
- **GitHub releases:** `GH_TOKEN`, `GITHUB_TOKEN`, or your `gh` login. A public repository doesn't need any.

The checksum of a release file is the one that GitHub publishes, so `otary` doesn't download the file. GitHub only has them for files from June 2025 or later.

### Using a pin

Declare the arg in the Containerfile **without a default**. A default goes stale after the first update, and hides a missing value.

```dockerfile
ARG DEBIAN

FROM ${DEBIAN} AS compile
ARG BOOTC_VERSION
ARG BOOTC_COMMIT
RUN git clone -q --depth 1 --branch "$BOOTC_VERSION" https://github.com/bootc-dev/bootc /src && \
    test "$(git -C /src rev-parse HEAD)" = "$BOOTC_COMMIT"
```

Then give it the value of a pin in `otary.toml`, with `"pin.NAME.FIELD"`:

```toml
[image.bootc]
context = "images/base"
args = { DEBIAN = "pin.debian.ref", BOOTC_VERSION = "pin.bootc.tag", BOOTC_COMMIT = "pin.bootc.commit" }
```

| Pin | Fields |
|---|---|
| git | `tag`, `version`, `commit` |
| image | `ref`, `tag`, `digest` |
| release | `tag`, `version`, `sha256.ARCH` |
| snapshot | `date` |

**A tag alone is an error.** An image that uses the `tag` or the `version` of a pin also has to use its `commit`, its `digest` or `ref`, or a `sha256`. The tag can move, and the hash wouldn't change. Check that value in the build, as above.

`version` is the tag without its leading `v`. `ref` is the image with its digest, such as `docker.io/library/debian@sha256:...`. Neither is in the file, because Renovate wouldn't update it.

A script can read the JSON file. If a test does, add the file to the `files` of that test.

### `otary pin list`

Shows each pin, and the images and tests that use it. It uses no network.

```console
$ otary pin list
bootc   v1.17.5  ddac66f78d36  image.bootc
caddy   v2.11.9  bbea4aeaadc8  image.web
debian  forky    d284dd278f6a  image.bootc, test.blog
```

### `otary pin remove NAME`

Deletes the file. It refuses while something uses the pin, and says what.

### The files

```json
{
  "type": "git",
  "url": "https://github.com/bootc-dev/bootc",
  "tag": "v1.17.5",
  "commit": "ddac66f78d36769b568cd46fd3fc90c0489508a9"
}
```

```json
{
  "type": "image",
  "image": "docker.io/library/debian",
  "tag": "forky",
  "digest": "sha256:d284dd278f6a1c62dccd4ec5f6a3fe6a4f332ffc73a9d9cc402886177026e754"
}
```

```json
{
  "type": "release",
  "repo": "caddyserver/caddy",
  "files": {
    "amd64": {
      "tag": "v2.11.9",
      "sha256": "bbea4aeaadc86b233c168cc33bad9daa1cbce756dc08949b783b45398f8e65cb"
    }
  }
}
```

```json
{
  "type": "snapshot",
  "url": "https://snapshot.debian.org/archive/debian",
  "date": "20261225T202854Z"
}
```

Each file of a release has its own `tag`, because Renovate can't update one tag for several checksums. They have to be the same.

A git, image or release pin can also have a `versioning` field. `otary` ignores it. It tells Renovate how to order the tags, for a project that doesn't follow semver. k0s needs it:

```json
"versioning": "regex:^v(?<major>\\d+)\\.(?<minor>\\d+)\\.(?<patch>\\d+)\\+k0s\\.(?<build>\\d+)$"
```

So does a fork, to follow only its own tags and not the ones of the original project.

### Updates with Renovate

This is the config that `init` prints. If you move the pins to another folder, change it here too:

```json
{
  "customManagers": [
    {
      "customType": "jsonata",
      "fileFormat": "json",
      "managerFilePatterns": ["/^pins/[^/]+\\.json$/"],
      "matchStrings": [
        "$[type='git'].{\"datasource\": \"git-tags\", \"depName\": url, \"packageName\": url, \"currentValue\": tag, \"currentDigest\": commit, \"versioning\": versioning}",
        "$[type='image'].{\"datasource\": \"docker\", \"depName\": image, \"packageName\": image, \"currentValue\": tag, \"currentDigest\": digest, \"versioning\": versioning}",
        "$[type='release'].$each(files, function($f) { {\"datasource\": \"github-release-attachments\", \"depName\": repo, \"packageName\": repo, \"currentValue\": $f.tag, \"currentDigest\": $f.sha256, \"versioning\": versioning} })",
        "$[type='snapshot'].{\"datasource\": \"custom.snapshot\", \"depName\": url, \"packageName\": url, \"currentValue\": date, \"versioning\": \"regex:^(?<major>\\\\d{8})T\\\\d{6}Z$\"}"
      ]
    }
  ],
  "customDatasources": {
    "snapshot": {
      "defaultRegistryUrlTemplate": "https://snapshot.debian.org/mr/timestamp/?archive=debian",
      "transformTemplates": ["{\"releases\": result.debian.{\"version\": $, \"releaseTimestamp\": $replace($, /^(....)(..)(..)T(..)(..)(..)Z$/, \"$1-$2-$3T$4:$5:$6Z\")}}"]
    }
  },
  "packageRules": [
    {
      "matchDatasources": ["custom.snapshot"],
      "minimumReleaseAge": "1 day",
      "schedule": ["* 0-3 * * 1"]
    }
  ]
}
```

Release pins need Renovate to have a GitHub token.

Renovate proposes a new date for the [snapshots](#package-snapshots) every Monday, and only one that is at least a day old. It takes the dates from Debian's list, for Ubuntu too: Ubuntu's server has no list, but accepts any date. For an urgent fix, change the date yourself.

An update changes only the pin, so two updates don't conflict. In a pull request, `otary plan` names the pin:

```console
$ otary plan --since HEAD^1
image.bootc  build  a9ae430b5a6f  bootc v1.17.5 -> v1.17.7
image.base   build  2c7f9ec34db7  bootc v1.17.5 -> v1.17.7 (bootc)
```

Only the values that an image uses count in its hash. A pin that nothing uses, or a change to its `versioning`, builds nothing. When you replace a value in `otary.toml` by a pin with the same value, the hash doesn't change either.

### In CI

- **Run on changes to the pins.** If the workflow has a `paths` filter, add the folder. Without it, an update runs no test.
- **Use the hash of an image in its cache key.** The version is no longer in the Containerfile, so a key made from that file gives you the old build after an update. Add the architecture to the key.
- **On a pull request,** GitHub checks out the merge with the target branch. Fetch two commits, and use `--since HEAD^1`.
- **On the main branch,** run `plan` again, since the commit before the push. When two updates merge one after the other, no pull request tested both.

A skip says that nothing changed since that commit. It doesn't say that its tests passed.

### When `plan` stops

- `otary.toml` uses a pin or a field that doesn't exist.
- A pin has a field that `otary` doesn't know, or misses one.
- The date of a snapshot is in the future.
- The files of a release have different tags.
- An image uses the tag of a pin, but not what the tag stands for.
- A release has a new tag, but a file kept its checksum. Renovate does that when the new release lacks the file.
- **A tag moved:** a git or release pin has the same tag, but another commit or checksum.

A moved tag is a mistake or an attack, and Renovate proposes it like any other update. Find out why it moved. To accept it, add the new commit or checksum to the pin, next to the one it repeats:

```json
"tag": "v1.17.5",
"commit": "1111111111111111111111111111111111111111",
"accepted_move": "1111111111111111111111111111111111111111"
```

It accepts only that one. Renovate never writes this field, so it shows in the review that a person did.

It also accepts a file that is the same in two releases, such as a public key. Check that the new release has the file first. The field then stays valid until the checksum changes, so a later release without the file isn't an error in `plan`. The download fails instead.

The tag of an image can move: that's how `forky` gets its updates, and the digest says which one you use.

### Package snapshots

`apt-get install` gives the latest packages, and a hash can't see that. With a snapshot, the packages depend only on the date. A new date builds every image that uses it, and that's how an image gets its security updates.

`otary` only passes the date to the build. The Containerfile has to use it:

| Distribution | URL |
|---|---|
| Debian | `https://snapshot.debian.org/archive/debian/DATE` and `https://snapshot.debian.org/archive/debian-security/DATE` |
| Ubuntu, for amd64 and arm64 | `https://snapshot.ubuntu.com/ubuntu/DATE` |

Copy the apt sources of the image to a temporary file, with these URLs, and point apt to it:

```
Dir::Etc::sourcelist "/tmp/snapshot.sources";
Dir::Etc::sourceparts "-";
Acquire::Check-Valid-Until "false";
Acquire::https::CAInfo "/run/ca-certificates.crt";
APT::Update::Error-Mode "any";
```

`APT_CONFIG` has the path of this config. The image keeps its own sources, so the machines that run it still see updates.

- **Give apt the certificates.** The official images have none. Mount the file from another image, for this step only. With plain HTTP, someone on the network could answer with the signed packages of another date.
- **`Check-Valid-Until`** is off because Debian's index expires after a week. apt still checks the signatures.
- **`Error-Mode`** makes `apt-get update` fail when a download fails. By default, it only prints a warning.
- **Don't use apt's own `--snapshot` on Ubuntu.** On arm64, 22.04 and 24.04 ignore it in a new container, without a warning, and install today's packages.

**A date in the future is an error.** Both servers answer it with today's packages, so it would pin nothing. For any other date, they take the last snapshot before it.

**The image can't be newer than the snapshot.** Some packages then don't install. The other way around works. To get both updates in one pull request, group them in the config of Renovate:

```json
{
  "packageRules": [
    {
      "groupName": "Debian",
      "matchPackageNames": ["docker.io/library/debian", "https://snapshot.debian.org/archive/debian"],
      "separateMajorMinor": false,
      "schedule": ["* 0-3 * * 1"]
    }
  ]
}
```

**If the snapshot is slow,** take only the index from it, and the packages from the normal server. apt gets a package from the snapshot when the normal server no longer has that version. In the sources, use `mirror+file:/tmp/mirrors.txt` as the URL, with this file (a tab before each `type` and `priority`):

```
http://archive.ubuntu.com/ubuntu	type:deb	priority:1
https://snapshot.ubuntu.com/ubuntu/20261225T202854Z	priority:2
```

### What a pin proves

A pin proves that you get the same bytes every time. It doesn't prove that they were good the first time. If a project signs its releases, check the signature when you review an update.

## Next

`otary` should also sign the UKI (unified kernel image) of the images, and find the ones that are already in a registry.

## License

[MIT](LICENSE)
