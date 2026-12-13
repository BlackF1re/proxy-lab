#!/usr/bin/env bash
set -Eeuo pipefail
root="$PWD"
test ! -f go.mod
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
upstream=910c90d29a1fa7b4e82eb4c23934f5a12548798f
lab=7f061a45f71b3bd0963f84011565b923c2ca3682
for item in upstream lab; do
  git init -q "$work/$item"
done
git -C "$work/upstream" remote add origin https://github.com/beck-8/subs-check.git
git -C "$work/upstream" fetch --depth=1 origin "$upstream"
git -C "$work/upstream" checkout --detach FETCH_HEAD
git -C "$work/lab" remote add origin https://github.com/BlackF1re/openwrt-repo.git
git -C "$work/lab" fetch --depth=1 origin "$lab"
git -C "$work/lab" checkout --detach FETCH_HEAD
test "$(git -C "$work/upstream" rev-parse HEAD)" = "$upstream"
test "$(git -C "$work/lab" rev-parse HEAD)" = "$lab"
for p in "$work/lab"/packages/subs-check/patches/*.patch; do
  git -C "$work/upstream" apply --check "$p"
  git -C "$work/upstream" apply "$p"
done
# One-time import. Ordinary builds never fetch the old project or apply patches.
for d in app assets check config export proxy save utils; do
  cp -a "$work/upstream/$d" "$root/"
done
cp "$work/upstream/"{main.go,init.go,go.mod,go.sum,LICENSE} "$root/"
mkdir -p tests publisher
cp "$work/lab/packages/subs-check/tests/lab-browser-smoke.cjs" tests/
cp "$work/lab/packages/subs-check/vps/"* publisher/
cp "$work/lab/packages/subs-check/LAB.md" docs/migration-notes.md
python3 tools/standalone.py
# Install standalone additions after importing originals.
cp tools/templates/standalone.go app/standalone.go
cp tools/templates/config.yaml config/config.example.yaml
cp tools/templates/sqlite_pure.go check/sqlite_pure.go
cp tools/templates/sqlite_cgo.go check/sqlite_cgo.go
python3 - <<'PY'
from pathlib import Path
p=Path("app/app.go");s=p.read_text();a="if config.GlobalConfig.ListenPort != \"\" {"
assert a in s
s=s.replace(a,'if err:=validateStandaloneListen(config.GlobalConfig.ListenPort);err!=nil{return err}\n\t'+a,1)
p.write_text(s)
# The standalone process uses the config directory as the private data root.
p=Path("app/standalone.go");s=p.read_text();s=s.replace('if e=os.MkdirAll(dir,0700);e!=nil{return e}','if e=os.MkdirAll(dir,0700);e!=nil{return e}')
p.write_text(s)
PY
rm tools/templates/*.go
go get modernc.org/sqlite@v1.39.1 github.com/mattn/go-sqlite3@v1.14.32
go mod tidy
gofmt -w $(find app assets check config export proxy save utils -name '*.go') main.go init.go
go mod verify
