#!/bin/sh
# Real local swarm. No published ports, trackers, external peers or host data.
set -eu
cd "$(dirname "$0")/../.."
dir=$(mktemp -d)
net=roarr-storage-$$
image=${QBIT_IMAGE:-lscr.io/linuxserver/qbittorrent:latest}
cleanup() {
  docker rm -fv "$net-dl" "$net-seed" >/dev/null 2>&1 || :
  docker network rm "$net" >/dev/null 2>&1 || :
  rm -rf "$dir"
}
trap cleanup EXIT
arch=$(docker version -f '{{.Server.Arch}}')
GOOS=linux GOARCH="$arch" CGO_ENABLED=0 go test -tags qbitlive -c -o "$dir/storage.test" ./internal/app
mkdir -p "$dir/config/qBittorrent"
sed 's/LocalHostAuth=false/LocalHostAuth=true/;s/CSRFProtection=false/CSRFProtection=true/' lab/scripts/qBittorrent.conf > "$dir/config/qBittorrent/qBittorrent.conf"
docker network create --internal "$net" >/dev/null
for role in seed dl; do
  name=$net-$role
  docker create --name "$name" --network "$net" --tmpfs /data:rw,size=48m,mode=1777 -e PUID=1000 -e PGID=1000 "$image" >/dev/null
  docker cp "$dir/config/." "$name:/config/"
  docker start "$name" >/dev/null
done
docker exec "$net-seed" sh -c 'dd if=/dev/zero of=/data/Fixture.2026.mkv bs=1M count=16 && chown abc /data/Fixture.2026.mkv'
ip=$(docker inspect -f '{{range.NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$net-seed")
docker cp "$dir/storage.test" "$net-dl:/tmp/storage.test"
docker exec -u 1000:1000 -e ROARR_STORAGE_SEED="$ip" "$net-dl" /tmp/storage.test -test.run '^TestQBitStorage$' -test.v -test.timeout 150s
