#!/usr/bin/env bash
# Install a fixed-size ext4 filesystem. Keep the original tree visible until
# the copy has completed, and retain it underneath the mount for recovery.
# The image is 32 GiB: at 8 GiB, actor snapshots and checkpoints filled it on
# every node once the larger worker pools ran, and gVisor sandboxes died with
# "no space left on device" (2026-12-01, HOME-141). A smaller existing image
# grows online.
# The mount uses online discard. Without it, blocks that sandboxes free stay
# allocated in the image file: on 2026-12-02 each node image held ~30 GiB on
# disk for ~3 GiB of state, and one node reached 81% used. The weekly fstrim
# timer was too slow for the churn.
set -euo pipefail
umask 077
state=/var/lib/ate
image=/var/lib/factory-ate.ext4
size=$((32 * 1024 ** 3))
entry="$image $state ext4 loop,discard 0 0"
# Fail when adding $1 bytes in directory $2 would leave 10% or less of its
# filesystem free: keep the backing filesystem above kubelet's
# nodefs.available threshold.
check_host_free() {
	local total available
	read -r total available < <(df -B1 --output=size,avail "$2" | tail -1)
	if ((available - $1 <= total / 10)); then
		echo "allocating the image would leave 10% or less free on the host" >&2
		exit 1
	fi
}
mkdir -p "$state"
if [[ ! -e "$image" ]]; then
	if mountpoint -q "$state"; then
		echo "unexpected existing mount at $state" >&2
		exit 1
	fi
	stage="$(mktemp -d /var/lib/.factory-ate.XXXXXX)"
	trap 'if mountpoint -q "$stage/fs"; then umount "$stage/fs" || exit 1; fi; rm -rf "$stage"' EXIT
	mkdir "$stage/fs"
	check_host_free "$size" "$stage"
	fallocate -l 32G "$stage/image"
	mkfs.ext4 -q -E nodiscard -m 0 "$stage/image"
	mount -o loop "$stage/image" "$stage/fs"
	read -r free < <(df -B1 --output=avail "$stage/fs" | tail -1)
	read -r used _ < <(du -sx -B1 "$state")
	read -r inodes _ < <(du -sx --inodes "$state")
	read -r ifree < <(df --output=iavail "$stage/fs" | tail -1)
	if ((used > free || inodes > ifree)); then
		echo "ate state exceeds usable image capacity (bytes or inodes)" >&2
		exit 1
	fi
	# Stopping k3s alone leaves containers (including atelet) running.
	if [[ -x /usr/local/bin/k3s-killall.sh ]]; then
		/usr/local/bin/k3s-killall.sh
	fi
	cp -a --one-file-system "$state/." "$stage/fs/"
	umount "$stage/fs"
	mv "$stage/image" "$image"
fi
if ! grep -Fxq "$entry" /etc/fstab; then
	# Replace an older entry for the image (for example without discard).
	sed -i "\\#^$image[[:space:]]#d" /etc/fstab
	echo "$entry" >>/etc/fstab
fi
systemctl daemon-reload
mountpoint -q "$state" || mount "$state"
if ! findmnt -no OPTIONS --mountpoint "$state" | tr , '\n' | grep -Fxq discard; then
	mount -o remount,discard "$state"
	fstrim "$state"
fi
dev="$(findmnt -no SOURCE --mountpoint "$state")"
losetup -j "$image" | cut -d: -f1 | grep -Fxq "$dev"
# Grow a smaller image online: extend the file, make the loop device read
# the new size, then grow the mounted filesystem.
current="$(stat -c %s "$image")"
if ((current < size)); then
	check_host_free "$((size - current))" "$(dirname "$image")"
	fallocate -l 32G "$image"
	losetup -c "$dev"
	resize2fs "$dev"
fi
mkdir -p /etc/systemd/system/k3s.service.d
printf '[Unit]\nRequiresMountsFor=%s\n' "$state" >/etc/systemd/system/k3s.service.d/20-ate.conf
