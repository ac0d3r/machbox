#!/bin/sh
# Installs or updates the guest agent from the directory this is in. The
# agent it replaces, if any, runs until the next boot.
set -eu
dir=$(dirname "$0")
mkdir -p /usr/local/libexec
install -m 755 "$dir/machbox-guest" /usr/local/libexec/machbox-guest
install -m 644 "$dir/machbox-guest.service" /etc/systemd/system/machbox-guest.service
systemctl daemon-reload
systemctl enable machbox-guest.service
# Its work is done after this boot; runs must not wait for it to look for
# another configuration.
touch /etc/cloud/cloud-init.disabled
sync
