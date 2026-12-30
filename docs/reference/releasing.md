# A release

Two commands build and check the release files and images for `linux/amd64`.

## The build image

`images/release/Containerfile` defines the build image, which contains the toolchains and the modules and crates from the lock files.
Its `ARG` lines specify the toolchain versions and checksums.
Building this image is the only step in a release build that needs network access:

```
podman build -t localhost/sealab-release:dev -f images/release/Containerfile .
```

## Build

`release/build OUT` takes a clean Git checkout, which can be read-only, and an `OUT` directory that is empty or does not exist.

Podman does not create a missing directory for `-v`, so create `OUT` outside the checkout first:

```
OUT=$(mktemp -d)
podman run --rm --network none -v "$PWD:/src:ro" -v "$OUT:/out" localhost/sealab-release:dev /src/release/build /out
```

Each binary is statically linked: `sealab-tether` links glibc, `sealab-bridge` and `sealab-svc-telemetry` link musl, and the others use only Go.
glibc is licensed under the LGPL 2.1, which gives users the right to rebuild `sealab-tether` with a different glibc.
The build image and the source code are enough to do so.
`release/build` works in the temporary directory `TMPDIR`, which stores the Go and Cargo caches for the run.
VERSION is the value that `sealab version` prints: the commit tag, or a Go pseudo-version if the commit has no tag.
Building a commit twice with the same build image is intended to produce the same `SHA256SUMS`.

| File | Contents |
|---|---|
| `sealab-VERSION-linux-amd64.tar.gz` | `bin/sealab`, `bin/sealab-tether`, `bin/sealab-bridge`, `share/sealab/VERSION/sealab.oci.tar`, `share/sealab/VERSION/telemetry.oci.tar`, and the licenses in `share/doc/sealab/` |
| `sealab-svc-git-VERSION-linux-amd64.tar.gz` | `sealab-svc-git` and its licenses |
| `sealab-VERSION.cdx.json` | the list of parts in CycloneDX 1.6 format: each binary with its modules or crates, their versions, and their checksums |
| `images.txt` | the manifest digest for each image, one per line as `HEX  NAME` |
| `install.sh` | a copy of `site/install.sh` |
| `SHA256SUMS` | the SHA-256 checksum of each file above |

`OUT/images/` contains the images, which are not release files: `images/sealab.oci.tar`, `images/sealab-svc-telemetry.oci.tar`, `images/sealab-svc-anthropic.oci.tar`, `images/sealab-svc-openai.oci.tar`, `images/sealab-svc-antigravity.oci.tar`, `images/sealab-svc-items.oci.tar`, and `images/sealab-bridge.oci.tar`.
The main archive includes exact copies of the first two images, so installing sealab does not require a registry.
A release publishes each image to `ghcr.io` as `ghcr.io/olix0r/NAME:VERSION`, without a `latest` tag.

Each image is built from scratch and contains its binary and `THIRD-PARTY` (the licenses for everything in the binary).
The `sealab` image also includes the files from `images/sealab/Containerfile`.
The images do not include a certificate authority (CA) bundle, so a service that calls a provider needs the host's bundle in its container.
The `sealab-bridge` binary includes its own certificate authorities.
Each image has the labels `org.opencontainers.image.source`, `org.opencontainers.image.version`, and `org.opencontainers.image.revision`.
`podman load -i FILE` loads the image as `localhost/NAME:VERSION`.

The git service requires git and an SSH client, so a release does not include an image for it.
`images/svc-git/Containerfile` builds an image from a directory containing the `sealab-svc-git` binary.

## Publish

Pushing a `v*` tag triggers `.github/workflows/release.yml`.
The workflow builds the release and compares the checksum of `SHA256SUMS` with the checksum in the tag message.
The tag message must contain a `SHA256SUMS: HEX` line, where HEX is the SHA-256 checksum of the `SHA256SUMS` file from building the tagged commit.
The workflow fails without that line.
The workflow then pushes each image to `ghcr.io` and fails if the registry returns a digest that differs from `images.txt`.
After that, it attests the files, the images, and the list of parts, and publishes the release last.
Rerun a failed job.
A manual run only builds the release.

To create the tag, first commit the version (`docs/reference/building.md`, "A version").
Then check out that commit with no changes and build the image as described in "The build image".
Create a tag before running the build, because the build reads VERSION from the tag:

```
git tag v0.1.0
```

Run the commands in "Build".
In the same shell, add the checksum to the tag message and push the tag:

```
git tag -f -a v0.1.0 -m v0.1.0 -m "SHA256SUMS: $(sha256sum < "$OUT/SHA256SUMS" | cut -d' ' -f1)"
git push REMOTE v0.1.0
```

Here, `v0.1.0` stands for the version and `REMOTE` for the GitHub repository remote.

A release relies on two repository settings:

- Immutable releases, which must be enabled before tagging.
- Private vulnerability reporting, which `SECURITY.md` references.

GitHub creates each new package as private.
After the first release that includes a new image, the operator manually makes that image's package public once.

## Check a file and an image of a release

```
gh attestation verify FILE --repo olix0r/sealab
gh attestation verify oci://ghcr.io/olix0r/NAME:VERSION --repo olix0r/sealab
```

`FILE` is a file listed in `SHA256SUMS`, and `NAME` is an image name.
`SHA256SUMS` itself does not have an attestation.

## Look for vulnerabilities

Run `release/check OUT` in the build image with network access, from the release checkout.
Its output changes from day to day, so it is not a release file:

```
podman run --rm -v "$PWD:/src:ro" -v "$OUT:/out:ro" localhost/sealab-release:dev /src/release/check /out
```

`release/check` runs `govulncheck` on each Go binary in the release files and images, and queries `api.osv.dev` for RustSec advisories on `bridge/Cargo.lock` and `tether/Cargo.lock`.
It fails for a Go vulnerability that a binary calls, and for each vulnerability in a crate that a binary includes.
It also reports whether SQLite in the telemetry service is the latest release, but does not fail on that check.

## The branch `stable`

The `stable` branch points to the commit of the latest release that is not a release candidate.
A Nix profile using `github:olix0r/sealab/stable` follows `stable`.
Move `stable` to the tagged commit after the release files are public.
Do not move `stable` for a release candidate.
