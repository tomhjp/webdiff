#!/bin/sh
# generate.sh makes the Go and Swift code from the protos in proto/.
# Run it from any directory, on the sandbox. The Mac only builds the code
# that it makes (docs/split/README.md, E4).
#
# All plugins run locally and are built from source. protoc-gen-go and
# protoc-gen-connect-go have the versions of their runtime modules in
# go.mod. protoc-gen-swift and protoc-gen-connect-swift have the minimum
# versions of their runtime packages in clients/WebdiffKit/Package.swift.
# The Swift plugins need a Swift toolchain (https://www.swift.org/install/).
# The script keeps the Swift plugins that it builds in
# ${XDG_CACHE_HOME:-~/.cache}/webdiff/protoc-plugins.
set -eu
cd "$(dirname "$0")/.."
bin=$(mktemp -d)
trap 'rm -rf "$bin"' EXIT
buf_version=v1.66.1
mod() { go list -m -f '{{.Version}}' "$1"; }
GOBIN=$bin go install "github.com/bufbuild/buf/cmd/buf@$buf_version"
GOBIN=$bin go install "google.golang.org/protobuf/cmd/protoc-gen-go@$(mod google.golang.org/protobuf)"
GOBIN=$bin go install "connectrpc.com/connect/cmd/protoc-gen-connect-go@$(mod connectrpc.com/connect)"

# swiftpkg prints the minimum version of the package at the GitHub URL $1
# in Package.swift.
swiftpkg() {
	v=$(sed -n "s|.*\.package(url: \"$1\", from: \"\([^\"]*\)\").*|\1|p" clients/WebdiffKit/Package.swift)
	if [ -z "$v" ]; then
		echo "generate.sh: no version for $1 in clients/WebdiffKit/Package.swift" >&2
		exit 1
	fi
	echo "$v"
}

# swiftplugin builds the product $2 of the package at the GitHub URL $1,
# at the tag $3, and puts it in $bin. It builds each version one time only.
# The binary has the Swift runtime in it, thus it continues to work after
# a change of the toolchain.
swiftplugin() {
	cache=${XDG_CACHE_HOME:-$HOME/.cache}/webdiff/protoc-plugins
	exe=$cache/$2-$3
	if [ ! -x "$exe" ]; then
		src=$bin/src-$2
		git -c advice.detachedHead=false clone -q --depth 1 --branch "$3" "$1" "$src"
		swift build --package-path "$src" -c release --static-swift-stdlib --product "$2"
		mkdir -p "$cache"
		cp "$src/.build/release/$2" "$exe.tmp"
		strip "$exe.tmp"
		mv "$exe.tmp" "$exe"
		rm -rf "$src"
	fi
	ln -s "$exe" "$bin/$2"
}
swiftplugin https://github.com/apple/swift-protobuf protoc-gen-swift \
	"$(swiftpkg https://github.com/apple/swift-protobuf)"
swiftplugin https://github.com/connectrpc/connect-swift protoc-gen-connect-swift \
	"$(swiftpkg https://github.com/connectrpc/connect-swift)"

PATH=$bin:$PATH
buf lint proto
rm -rf gen clients/WebdiffKit/Sources/WebdiffProto
# The output paths in the templates are relative to the top of the repo.
buf generate proto --template proto/buf.gen.yaml
# The clients use only the hub service.
buf generate proto --template proto/buf.gen.swift.yaml --path proto/webdiff/hub
