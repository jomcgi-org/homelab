#!/usr/bin/env bash
# Install a fixed-size ext4 filesystem. Keep the original tree visible until
# the copy has completed, and retain it underneath the mount for recovery.
# At 8 GiB, actor snapshots and checkpoints filled the image on every node
# once the larger worker pools ran, and gVisor sandboxes died with "no space
# left on device" (2026-12-01, HOME-141). At 32 GiB, snapshots/ (15-23 GiB)
# and actors/ (3-12 GiB) kept one node at 97-100% for ~12 h, and actor
# suspends crashed (2026-12-03). The image size is now:
#   ATE_IMAGE_GIB, when set (a whole number of GiB, for one node), or
#   25% of the filesystem that holds the image (the root filesystem), at
#   least 32 GiB and at most 64 GiB.
# A smaller existing image grows online. A larger existing image keeps its
# size: the script never shrinks it.
# The mount uses online discard. Without it, blocks that sandboxes free stay
# allocated in the image file: on 2026-12-02 each node image held ~30 GiB on
# disk for ~3 GiB of state, and one node reached 81% used. The weekly fstrim
# timer was too slow for the churn.
set -euo pipefail
umask 077
state=/var/lib/ate
image=/var/lib/factory-ate.ext4
gib=$((1024 ** 3))
if [[ -n "${ATE_IMAGE_GIB:-}" ]]; then
	if [[ ! "$ATE_IMAGE_GIB" =~ ^[1-9][0-9]*$ ]]; then
		echo "ATE_IMAGE_GIB must be a whole number of GiB" >&2
		exit 1
	fi
	size=$((ATE_IMAGE_GIB * gib))
else
	read -r root_total < <(df -B1 --output=size "$(dirname "$image")" | tail -1)
	size=$((root_total / 4 / gib * gib))
	((size >= 32 * gib)) || size=$((32 * gib))
	((size <= 64 * gib)) || size=$((64 * gib))
fi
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
# umask 077 protects the backing image file and staging dir, but /var/lib/ate
# itself must be 0755 so gVisor forkd (running as nobody) can traverse
# /var/lib/ate/forkd-bin.
chmod 0755 "$state"
if [[ ! -e "$image" ]]; then
	if mountpoint -q "$state"; then
		echo "unexpected existing mount at $state" >&2
		exit 1
	fi
	stage="$(mktemp -d /var/lib/.factory-ate.XXXXXX)"
	trap 'if mountpoint -q "$stage/fs"; then umount "$stage/fs" || exit 1; fi; rm -rf "$stage"' EXIT
	mkdir "$stage/fs"
	check_host_free "$size" "$stage"
	fallocate -l "$size" "$stage/image"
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
	sed -i "\\#^${image}[[:space:]]#d" /etc/fstab
	echo "$entry" >>/etc/fstab
fi
systemctl daemon-reload
mountpoint -q "$state" || mount "$state"
chmod 0755 "$state"
if ! grep -Fxq discard < <(findmnt -no OPTIONS --mountpoint "$state" | tr , '\n'); then
	mount -o remount,discard "$state"
	fstrim "$state"
fi
dev="$(findmnt -no SOURCE --mountpoint "$state")"
grep -Fxq "$dev" < <(losetup -j "$image" | cut -d: -f1)
# Grow a smaller image online: extend the file, make the loop device read
# the new size, then grow the mounted filesystem. Keep a larger image as it
# is: an operator can have grown it past the computed size.
current="$(stat -c %s "$image")"
if ((current < size)); then
	check_host_free "$((size - current))" "$(dirname "$image")"
	fallocate -l "$size" "$image"
	losetup -c "$dev"
	resize2fs "$dev"
	fstrim "$state"
fi
k3s_service="${K3S_SERVICE:-k3s}"
mkdir -p "/etc/systemd/system/${k3s_service}.service.d"
printf '[Unit]\nRequiresMountsFor=%s\n' "$state" >"/etc/systemd/system/${k3s_service}.service.d/20-ate.conf"
