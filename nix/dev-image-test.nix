# The image of the package `dev-image`, unpacked into a directory, with its
# tools run under the variables of the image. It needs no machine: the links
# of the image lead into the store, which holds each path that the program of
# the image names. It runs no container, so it does not hold that the image
# loads, or that a task of it starts.
{
  pkgs,
  # The program that writes the image.
  image,
  # The tree of the flake, whose Go builds here with no network.
  source,
}:
pkgs.runCommand "sealab-dev-image-test" { nativeBuildInputs = [ pkgs.jq ]; } ''
  mkdir image root
  ${image} >image.tar
  tar -xf image.tar -C image
  rm image.tar
  for layer in $(jq -r '.[0].Layers[]' image/manifest.json); do
    tar -xf "image/$layer" -C root --no-same-owner
    chmod -R u+w root
    rm "image/$layer"
  done
  config=image/$(jq -r '.[0].Config' image/manifest.json)
  root=$PWD/root
  test "$(jq -r .config.User "$config")" = 1000:1000

  # The image holds the file to which each link leads, and not only the store
  # of this build.
  for tool in claude codex agy sealab go gofmt govulncheck rustc cargo rustfmt \
    cargo-clippy jj git patch cc gcc ld ar pkg-config make setsid ssh openssl \
    bash python3 curl jq; do
    target=$(readlink -f "$root/bin/$tool")
    # A relative link can end below the root itself.
    target=''${target#"$root"}
    test -x "$root$target" || { echo "the image lacks $tool" >&2; exit 1; }
  done

  mapfile -t variables < <(jq -r '.config.Env[]' "$config")
  variable() {
    jq -r --arg name "$1" '.config.Env[] | select(startswith($name + "=")) | ltrimstr($name + "=")' "$config"
  }
  # `go` asks the public proxy, and the image's own modules when the proxy does
  # not answer. It writes below GOPATH, so that is in the memory of the task.
  proxy=$(variable GOPROXY)
  modules=''${proxy#"https://proxy.golang.org|file://"}
  test "$modules" != "$proxy" || { echo "GOPROXY is $proxy" >&2; exit 1; }
  test -d "$root$modules" || { echo "the image lacks its modules" >&2; exit 1; }
  test "$(variable GOSUMDB)" = sum.golang.org || { echo "GOSUMDB is $(variable GOSUMDB)" >&2; exit 1; }
  test "$(variable GOPATH)" = /tmp/go || { echo "GOPATH is $(variable GOPATH)" >&2; exit 1; }
  mkdir home tmp
  # A task has a home that it cannot write, and here there is none.
  run() {
    env -i "''${variables[@]}" PATH="$root/bin" HOME="$PWD_TOP/home" TMPDIR="$PWD_TOP/tmp" \
      GOCACHE="$PWD_TOP/tmp/go-build" CARGO_HOME="$PWD_TOP/tmp/cargo" \
      XDG_CONFIG_HOME="$PWD_TOP/tmp/config" GOPATH="$PWD_TOP/tmp/go" "$@"
  }
  PWD_TOP=$PWD

  run go version
  run cargo --version
  run rustfmt --version
  run cargo clippy --version
  run jj --version
  run setsid --version

  # Cargo compiles, links, tests and lints a package that needs no crate.
  mkdir -p crate/src
  printf '[package]\nname = "t"\nversion = "0.0.0"\nedition = "2024"\n' >crate/Cargo.toml
  printf 'fn main() {}\n' >crate/src/main.rs
  (
    cd crate
    run cargo build --offline
    run cargo test --offline
    run cargo clippy --offline -- -D warnings
    run cargo fmt --check
  )

  # The modules of the image hold what the Go of this tree needs, with cgo for
  # SQLite, and go.mod stays as it is.
  cp -r ${source} src
  chmod -R u+w src
  (
    cd src
    run go vet ./...
    run go build -o "$PWD_TOP/tmp/bin/" ./cmd/...
    cmp go.mod ${source}/go.mod
  )
  touch $out
''
