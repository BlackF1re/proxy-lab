#!/bin/sh
set -eu

name=subs-check-sub-store
image=xream/sub-store@sha256:324d9ad0922ec7255de504bac33dc5ba857a7c8644fa12c8d18ea527c6010114
# Verify that Sub-Store can read and serve its subscription index.
probe='node -e '\''fetch("http://127.0.0.1:3000/api/subs",{signal:AbortSignal.timeout(2500)}).then(async r=>{if(!r.ok||(await r.json()).status!=="success")process.exitCode=1}).catch(()=>{process.exitCode=1})'\'''

if [ "$(docker inspect -f '{{if .Config.Healthcheck}}{{index .Config.Healthcheck.Test 1}}{{end}}' "$name" 2>/dev/null || true)" = "$probe" ]; then
	exit 0
fi

backup=
rollback() {
	docker rm -f "$name" >/dev/null 2>&1 || true
	if [ -n "$backup" ]; then
		docker rename "$backup" "$name"
		docker start "$name" >/dev/null
	fi
}
if docker container inspect "$name" >/dev/null 2>&1; then
	previous="$name-before-healthcheck"
	docker stop -t 5 "$name" >/dev/null
	if ! docker rename "$name" "$previous"; then
		docker start "$name" >/dev/null
		exit 1
	fi
	backup=$previous
fi
trap rollback EXIT
docker run -d --name "$name" --restart unless-stopped \
	--memory 256m --pids-limit 128 --log-driver local \
	--health-cmd "$probe" --health-start-period 15s --health-start-interval 3s \
	--health-interval 30s --health-timeout 4s --health-retries 3 \
	-p 127.0.0.1:18343:3000 \
	-e SUB_STORE_BACKEND_API_HOST=0.0.0.0 -e SUB_STORE_BACKEND_API_PORT=3000 \
	-v /var/lib/subs-check-sub-store:/opt/app/data "$image" >/dev/null

for attempt in 1 2 3 4 5 6 7 8; do
	if [ "$(docker inspect -f '{{.State.Health.Status}}' "$name")" = healthy ]; then
		trap - EXIT
		if [ -n "$backup" ]; then docker rm "$backup" >/dev/null; fi
		printf '%s\n' 'Sub-Store is healthy'
		exit 0
	fi
	sleep 2
done
printf '%s\n' 'Sub-Store failed its healthcheck' >&2
exit 1
