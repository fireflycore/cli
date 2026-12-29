#!/usr/bin/env bash
# 默认在三个同级仓库中构建内部联合包。公开发行只从 CLI 仓库打包主程序。
set -euo pipefail
export GOWORK=off CGO_ENABLED=0 LC_ALL=C COPYFILE_DISABLE=1
cli=$(cd "$(dirname "$0")/.." && pwd)
root=$(dirname "$cli")
cd "$cli"
sha() { shasum -a 256 "$@" | awk '{print $1}'; }
# 对实际编译的源码及模块文件求摘要，包含尚未提交的本地候选文件。
sources() {
  (cd "$root/$1"
   { printf '%s\n' go.mod go.sum; find cmd internal -type f -name '*.go' | sort; } |
     while IFS= read -r file; do printf '%s\0' "$file"; done | xargs -0 shasum -a 256 | sha)
}
if [[ ${1:-} == --sources ]]; then
  for repo in sidecar-agent api-gateway; do echo "$repo $(sources "$repo")"; done
  exit 0
fi
joint=true
if [[ ${1:-} == --standalone ]]; then
  joint=false
  shift
fi
version=${1:?usage: package.sh [--standalone] dev|vX.Y.Z GOOS GOARCH [output]}
os=${2:?missing GOOS}
arch=${3:?missing GOARCH}
case "$os/$arch" in
  linux/amd64|linux/arm64|darwin/amd64|darwin/arm64|windows/amd64) ;;
  *) echo "unsupported platform" >&2; exit 1 ;;
esac
if [[ $version != dev && ! $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "invalid release tag" >&2; exit 1
fi
prefix=cli
if $joint; then prefix=firefly-control-plane; fi
mkdir -p "${4:-dist/$prefix}"
dest=$(cd "${4:-dist/$prefix}" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
name=$prefix-$version-$os-$arch
dir=$tmp/$name
mkdir "$dir"
suffix=''
if [[ $os == windows ]]; then suffix=.exe; fi
export GOOS=$os GOARCH=$arch
test "$(go env GOVERSION)" = go1.27.3
cp LICENSE README.md release.lock "$dir/"
printf 'version %s\n' "$version" > "$dir/SOURCES"
tag() { awk -v repo="$1" '$1 == repo { print $2 }' release.lock; }
for repo in sidecar-agent api-gateway go-layout; do
  [[ $(tag "$repo") =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "missing or invalid pin for $repo" >&2; exit 1; }
done
check_source() {
  local repo=$1 ref=$2 folder="$root/$1" rev state actual expected changes
  rev=$(git -C "$folder" rev-parse HEAD)
  state=clean
  changes=$(git -C "$folder" status --porcelain --untracked-files=all)
  if [[ -n $changes ]]; then state=modified; fi
  if [[ $version != dev ]]; then
    [[ $state == clean && $(git -C "$folder" rev-parse "refs/tags/$ref^{commit}") == "$rev" ]] ||
      { echo "$repo must be clean and match $ref" >&2; exit 1; }
  fi
  actual=$(sources "$repo")
  if [[ $repo != cli ]]; then
    expected=$(awk -v repo="$repo" '$1 == repo {print $3}' release.lock)
    [[ $actual == "$expected" ]] || { echo "$repo source mismatch" >&2; exit 1; }
  fi
  printf '%s %s %s %s\n' "$repo" "$rev" "$state" "$actual"
}
inventory() {
  check_source cli "$version"
  if $joint; then
    check_source sidecar-agent "$(tag sidecar-agent)"
    check_source api-gateway "$(tag api-gateway)"
  fi
}
# 联合包所有二进制须与 CLI 模块锁定的契约版本和校验和一致。
contract=github.com/fireflycore/go-control-contract
contract_version=$(awk -v dep="$contract" '$1==dep {print $2}' go.mod)
contract_sum=$(awk -v dep="$contract" -v version="$contract_version" '$1==dep && $2==version {print $3}' go.sum)
[[ $contract_version =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ && $contract_sum == h1:* ]] || { echo "missing control contract pin" >&2; exit 1; }
inventory > "$tmp/before"
cat "$tmp/before" >> "$dir/SOURCES"
build() {
  local repo=$1 pkg=$2 binary="$dir/$3$suffix" flags=$4
  (cd "$root/$repo"
   go build -mod=readonly -trimpath -ldflags="-s -w $flags" -o "$binary" "./cmd/$pkg"
   go version -m "$binary" > "$tmp/info"
   grep -Fq "vcs.revision=$(git rev-parse HEAD)" "$tmp/info"
   awk -v dep="$contract" -v version="$contract_version" -v sum="$contract_sum" '$1=="dep" && $2==dep && $3==version && $4==sum {ok=1} END {exit !ok}' "$tmp/info")
}
pkg=github.com/fireflycore/cli/internal
flags="-X $pkg/cli.Version=$version -X $pkg/cli.TemplateVersion=$(tag go-layout)"
binaries=(firefly)
if $joint; then
  binaries+=(firefly-sidecar-preflight firefly-gateway-preflight)
  build sidecar-agent preflight firefly-sidecar-preflight ''
  build api-gateway preflight firefly-gateway-preflight ''
  flags+=" -X $pkg/release.SidecarSHA256=$(sha "$dir/firefly-sidecar-preflight$suffix")"
  flags+=" -X $pkg/release.GatewaySHA256=$(sha "$dir/firefly-gateway-preflight$suffix")"
fi
build cli firefly firefly "$flags"
inventory > "$tmp/after"
cmp "$tmp/before" "$tmp/after"
(cd "$dir"; shasum -a 256 LICENSE README.md SOURCES release.lock firefly* > SHA256SUMS)
cd "$tmp"
mkdir unpacked
if [[ $os == windows ]]; then
  archive=$name.zip
  zip -q -r "$archive" "$name"
  unzip -q "$archive" -d unpacked
else
  archive=$name.tar.gz
  tar -czf "$archive" "$name"
  tar -xzf "$archive" -C unpacked
fi
(cd "unpacked/$name"
 shasum -a 256 -c SHA256SUMS
 for binary in "${binaries[@]}"; do test -x "$binary$suffix"; done
 files=(firefly*)
 [[ ${#files[@]} == ${#binaries[@]} ]]
 if [[ $os/$arch == "$(go env GOHOSTOS)/$(go env GOHOSTARCH)" ]]; then
   "./firefly$suffix" --version | grep -F -- "$version"
   "./firefly$suffix" create --help | grep -F -- "$(tag go-layout)"
   if ! $joint; then
     # 单程序版必须在读取配置、调用预检或操作 Consul 前停止切换。
     if FIREFLY_ROUTING_ACTIVATE_TOKEN=test "./firefly$suffix" release activate \
       --env dev --cluster a --namespace demo --digest "$(sha release.lock)" \
       --expect-index 0 --expect-generation 0 --consul http://127.0.0.1:1 \
       --sidecar-config missing --gateway-config missing > "$tmp/activation" 2>&1; then
       exit 1
     fi
     grep -Fq 'joint CLI bundle' "$tmp/activation"
   fi
 fi)
shasum -a 256 "$archive" > "$archive.sha256"
mv "$archive" "$archive.sha256" "$dest/"
echo "$dest/$archive"
