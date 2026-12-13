#!/bin/sh
set -eu
umask 077
cd "$(dirname "$0")"
site=$(readlink -f /etc/nginx/sites-enabled/sub.blackfire.icu)
snippet=/etc/nginx/snippets/subs-check-publisher.conf
test -f "$site"
python3 -c 'import yaml'
nginx -t

install -d -m 0700 /etc/subs-check-publisher /var/lib/subs-check-sub-store
for credential in read upload; do
	file=/etc/subs-check-publisher/$credential
	if [ ! -s "$file" ]; then
		openssl rand -hex 32 > "$file"
	fi
done
sh ./sub-store.sh
install -D -m 0755 publisher.py /usr/local/libexec/subs-check-publisher.py
install -m 0644 subs-check-publisher.service /etc/systemd/system/
systemctl daemon-reload
systemctl enable subs-check-publisher.service
systemctl restart subs-check-publisher.service
for i in 1 2 3 4 5; do
	code=$(curl --max-time 3 -s -o /dev/null -w '%{http_code}' -X PUT http://127.0.0.1:18341/aggregate/upload/publication.yaml || true)
	[ "$code" != 401 ] || break
	sleep 1
done
test "$code" = 401

backup=$(mktemp -d /var/backups/subs-check-nginx.XXXXXX)
cp -p "$site" "$backup/site"
if [ -f "$snippet" ]; then cp -p "$snippet" "$backup/snippet"; fi
rollback() {
	cp -p "$backup/site" "$site"
	if [ -f "$backup/snippet" ]; then
		cp -p "$backup/snippet" "$snippet"
	else
		rm -f "$snippet"
	fi
}
install -m 0644 nginx.conf "$snippet"
if ! grep -Fq "include $snippet;" "$site"; then
	if ! awk -v snippet="$snippet" '
		{ print }
		/^[[:space:]]*listen 127\.0\.0\.1:8444 ssl;[[:space:]]*$/ {
			print "    include " snippet ";"; matches++
		}
		END { if (matches != 1) exit 1 }
	' "$site" > "$backup/newsite"; then
		rollback
		exit 1
	fi
	cat "$backup/newsite" > "$site"
fi
if ! nginx -t || ! systemctl reload nginx; then
	rollback
	nginx -t && systemctl reload nginx
	exit 1
fi
