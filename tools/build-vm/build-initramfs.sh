#!/bin/sh
# Builds the qemu direct-boot build VM's kernel and minimal initramfs for one
# architecture, ARCH: aarch64 or x86_64, the host's. Both the kernel with its
# modules (Alpine's linux-virt) and Alpine's static busybox are pinned here
# and fetched into tools/build-vm/.cache/<ARCH>/. warden-io is the kit pin's,
# the version go.mod requires.
#
# Output: tools/build-vm/output/vmlinuz, initramfs.cpio.gz and its
# link-channel stamp
#
# Dependencies: curl, cpio, gzip, tar, go, sha256sum or shasum
# Usage: make assets, which make build runs. It copies the output to where the
#        driver embeds it from, and runs
#        ARCH=x86_64 ./tools/build-vm/build-initramfs.sh

set -eu

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
OUTPUT_DIR="$SCRIPT_DIR/output"
ROOTFS_DIR="$SCRIPT_DIR/.rootfs"

# Pinned for reproducible assets. Alpine keeps only a branch's current
# package, so when it moves the download fails: set both the version and each
# architecture's checksum from the new one, and its source in the file sources,
# which every release offers.
# ALPINE_VERSION and BUSYBOX_VERSION match tools/firecracker-vm/build-initramfs.sh
# in buildwarden.
ALPINE_VERSION="3.21"
BUSYBOX_VERSION="1.37.0-r15"
LINUX_VERSION="6.12.120-r0"
ARCH="${ARCH:-}"
case "$ARCH" in
aarch64)
    GUEST_GOARCH="arm64"
    BUSYBOX_SHA256="47e3f057ab7742f95245a61d9bd0908f67bcb5660777b9dbab03de1c8eb51b76"
    LINUX_SHA256="6765e153d29e3e4a9083fada92b3b84eeaaa772dfa4d06fdbf022ad897e86b6c"
    ;;
x86_64)
    GUEST_GOARCH="amd64"
    BUSYBOX_SHA256="70b3e33622ef605102f3d0d589ff8bc3aa7f7b10438348f7e78b867225f5f92c"
    LINUX_SHA256="9b7196c3b70bde14650e816913cbcf033c83694ec11882a597ff78daed8ef9ed"
    ;;
*)
    echo "Error: ARCH must be aarch64 or x86_64, not '$ARCH'; make assets sets it" >&2
    exit 1
    ;;
esac
ALPINE_MIRROR="https://dl-cdn.alpinelinux.org/alpine/v${ALPINE_VERSION}/main/${ARCH}"
CACHE_DIR="$SCRIPT_DIR/.cache/$ARCH"
BUSYBOX_APK="busybox-static-${BUSYBOX_VERSION}.apk"
LINUX_APK="linux-virt-${LINUX_VERSION}.apk"

mkdir -p "$OUTPUT_DIR" "$CACHE_DIR"

# fetch_apk PACKAGE APK SHA256 NAME: downloads APK, Alpine's PACKAGE, unless
# the cache has it, and checks it; NAME is the prefix of the two values that
# pin it here.
fetch_apk() {
    if [ ! -f "$CACHE_DIR/$2" ]; then
        echo "Downloading $2..."
        if ! curl -fsSL "${ALPINE_MIRROR}/$2" -o "$CACHE_DIR/$2.part"; then
            echo "Error: Alpine $ALPINE_VERSION no longer has $2 for $ARCH; set" >&2
            echo "$4_VERSION and $4_SHA256 in $0 to the current" >&2
            echo "$1 (its APKINDEX) and rebuild." >&2
            exit 1
        fi
        mv "$CACHE_DIR/$2.part" "$CACHE_DIR/$2"
    fi
    # macOS ships shasum but not sha256sum.
    if command -v sha256sum >/dev/null 2>&1; then
        (cd "$CACHE_DIR" && echo "$3  $2" | sha256sum -c -)
    else
        (cd "$CACHE_DIR" && echo "$3  $2" | shasum -a 256 -c -)
    fi
}

fetch_apk busybox-static "$BUSYBOX_APK" "$BUSYBOX_SHA256" BUSYBOX
fetch_apk linux-virt "$LINUX_APK" "$LINUX_SHA256" LINUX

# check_source APK: refuses a package that another source built than the one
# the file sources pins for it, by what the package says of itself, so that a
# package is never moved without its source.
check_source() {
    # tar stops after the apk's data segment, hence || true.
    info="$(tar -xzOf "$CACHE_DIR/$1" .PKGINFO 2>/dev/null || true)"
    recipe="recipe"
    for field in origin pkgver commit license; do
        recipe="$recipe $(printf '%s\n' "$info" | sed -n "s/^$field = //p")"
    done
    if ! grep -qxF "$recipe" "$SCRIPT_DIR/sources"; then
        echo "Error: $1 was built from this source, which tools/build-vm/sources" >&2
        echo "does not have:" >&2
        echo "  $recipe" >&2
        echo "Set it there, with its files, and in tools/build-vm/source-offer.txt." >&2
        exit 1
    fi
}

check_source "$BUSYBOX_APK"
check_source "$LINUX_APK"

echo "Building build-vm initramfs ($ARCH)..."
rm -rf "$ROOTFS_DIR"
mkdir -p "$ROOTFS_DIR"

for dir in bin sbin dev proc sys etc tmp shared etc/ssl/certs; do
    mkdir -p "$ROOTFS_DIR/$dir"
done

# Empty CA bundle for warden-io to append the relay's ephemeral CA to
touch "$ROOTFS_DIR/etc/ssl/certs/ca-certificates.crt"

# Busybox (static). tar stops after the apk's data segment, hence || true;
# the check after it reports a failed extraction.
rm -rf "$CACHE_DIR/busybox-extract"
mkdir -p "$CACHE_DIR/busybox-extract"
tar -xzf "$CACHE_DIR/$BUSYBOX_APK" -C "$CACHE_DIR/busybox-extract" 2>/dev/null || true
if [ ! -f "$CACHE_DIR/busybox-extract/bin/busybox.static" ]; then
    echo "Error: $CACHE_DIR/$BUSYBOX_APK has no bin/busybox.static; delete it and rerun" >&2
    exit 1
fi
cp "$CACHE_DIR/busybox-extract/bin/busybox.static" "$ROOTFS_DIR/bin/busybox"
rm -rf "$CACHE_DIR/busybox-extract"
chmod 755 "$ROOTFS_DIR/bin/busybox"

for cmd in sh mount mkdir cat echo ip ln ls sleep date rm set grep \
           awk sed head insmod modprobe wget ping kill wait \
           hostname env wc tr udhcpc printf; do
    ln -s busybox "$ROOTFS_DIR/bin/$cmd"
done
ln -s ../bin/busybox "$ROOTFS_DIR/sbin/ip"
ln -s ../bin/busybox "$ROOTFS_DIR/sbin/insmod"

# The kernel, and the modules the init loads, from the one package. tar stops
# after the apk's data segment here too; each file is checked instead.
KERNEL_DIR="$CACHE_DIR/kernel-extract"
rm -rf "$KERNEL_DIR"
mkdir -p "$ROOTFS_DIR/lib/modules" "$KERNEL_DIR"
tar -xzf "$CACHE_DIR/$LINUX_APK" -C "$KERNEL_DIR" 2>/dev/null || true
if [ ! -f "$KERNEL_DIR/boot/vmlinuz-virt" ]; then
    echo "Error: $CACHE_DIR/$LINUX_APK has no boot/vmlinuz-virt; delete it and rerun" >&2
    exit 1
fi
cp "$KERNEL_DIR/boot/vmlinuz-virt" "$OUTPUT_DIR/vmlinuz"
KVER=$(ls "$KERNEL_DIR/lib/modules/" | head -1)
for mod in \
    fs/netfs/netfs.ko.gz \
    net/9p/9pnet.ko.gz \
    net/9p/9pnet_virtio.ko.gz \
    fs/9p/9p.ko.gz \
    net/core/failover.ko.gz \
    drivers/net/net_failover.ko.gz \
    drivers/net/virtio_net.ko.gz \
    net/packet/af_packet.ko.gz; do
    src="$KERNEL_DIR/lib/modules/$KVER/kernel/$mod"
    if [ ! -f "$src" ]; then
        echo "Error: $LINUX_APK has no module $mod, which the init loads" >&2
        exit 1
    fi
    gzip -dc "$src" > "$ROOTFS_DIR/lib/modules/$(basename "$mod" .gz)"
done
rm -rf "$KERNEL_DIR"

# Cross-compile warden-io for the build VM, at the kit pin, without the
# builder's paths, as the driver itself
echo "  Cross-compiling warden-io (linux/$GUEST_GOARCH)..."
(cd "$REPO_ROOT" && GOOS=linux GOARCH="$GUEST_GOARCH" CGO_ENABLED=0 \
    go build -trimpath -ldflags="-s -w" -o "$ROOTFS_DIR/bin/warden-io" \
    github.com/buildwarden/buildwarden/cmd/warden-io)

# Init script
cp "$SCRIPT_DIR/init" "$ROOTFS_DIR/init"
chmod 755 "$ROOTFS_DIR/init"

# udhcpc's script for the init's one DHCP request: it records the lease
# and configures nothing. Kept identical in tools/build-vm/build-initramfs.sh
# and tools/firecracker-vm/build-initramfs.sh (a tier-0 test checks).
cat > "$ROOTFS_DIR/etc/warden-lease.sh" <<'LEASE'
#!/bin/sh
# udhcpc script: records the build link's lease for init and configures
# nothing (no address, route or resolver; init applies them). A value that
# is not a dotted quad is not recorded.
case "$1" in
    bound | renew)
        gw="${router%% *}"
        for v in "$ip" "$subnet" "$gw"; do
            echo "$v" | grep -q '^[0-9]\{1,3\}\.[0-9]\{1,3\}\.[0-9]\{1,3\}\.[0-9]\{1,3\}$' || exit 0
        done
        printf 'ip=%s\nmask=%s\nrouter=%s\n' "$ip" "$subnet" "$gw" > /tmp/warden-lease
        ;;
esac
exit 0
LEASE
chmod 755 "$ROOTFS_DIR/etc/warden-lease.sh"

# Pack
(cd "$ROOTFS_DIR" && find . | cpio -o -H newc 2>/dev/null | gzip -9) \
    > "$OUTPUT_DIR/initramfs.cpio.gz"

rm -rf "$ROOTFS_DIR"
# The link-channel stamp (buildlink.Channel): this init takes the build link
# per build, so warden accepts the initramfs.
echo "WARDEN_LINK_CHANNEL=1" > "$OUTPUT_DIR/link-channel"
echo "Build VM initramfs: $(ls -lh "$OUTPUT_DIR/initramfs.cpio.gz" | awk '{print $5}')"
