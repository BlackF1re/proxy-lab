#!/bin/sh
# Only copied into the isolated benchmark image, never the service APK.
set -eu
cd /root
package=kmod-e1000-6.12.112-r1.apk
printf '%s  %s\n' d6811ba094988bcf9a72664ec0a93ab9a9402c3bec49c883daaa0b556247248d "$package" | sha256sum -c -
# The content digest above is the trust anchor for this one file. No
# network, no repository indexes, no permanent trust changes.
exec apk --no-network --repositories-file /dev/null --allow-untrusted add "/root/$package"
