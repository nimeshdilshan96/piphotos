# Deploying PiPhotos

For a first installation, follow the [build and installation guide](../../README.md#install). For an existing service, record the running release, check the source mount and take a [backup](backup-and-rollback.md) first. Keep the previous binary until the new gallery is verified.

## Build machine

Use a checkout of the reviewed release. Replace the example SSH destination and choose the [OS architecture](../../README.md#which-build-for-your-pi). The commands below assume a 64-bit Pi.

```sh
git status --short
git rev-parse HEAD
go test -count=1 ./...
go vet ./...
node --check internal/web/static/app.js
make pi ARCH=arm64
make deploy PI=pi@192.168.1.50 ARCH=arm64
```

The deploy target rebuilds, copies the binary and [service unit](../../deploy/piphotos.service), enables and restarts PiPhotos, then checks health. It replaces the installed unit and preserves /etc/default/piphotos. Keep local unit overrides in systemd drop-ins. The target does not create a rollback snapshot. The Go binary embeds the frontend and offline dataset. Pulling source alone leaves the running service unchanged.

## On the Pi

Check that the configured photos directory resolves to the expected storage and the service account can read it. For removable storage, configure [mount ordering](../../README.md#photos-on-a-usb-drive) and PIPHOTOS_SOURCE_MOUNT. Keep SQLite on local storage, and configure `PIPHOTOS_STATE_BACKUP` on a private `0700` directory (such as an ext4 external drive) for nightly snapshots. Enable processing first and verify indexing before enabling map sharing. Optional Milestone 4 review features are independently controlled and off by default: `PIPHOTOS_TAGS=true` enables reviewed tags and immediate tag search (with optional `PIPHOTOS_TAG_MIN_CONFIDENCE`, default `0.35`, filtering unreviewed suggestions), and `PIPHOTOS_DUPLICATES=true` enables read-only duplicate review (original files are never removed). Automated tagging requires the separate sandboxed ARM64 SigLIP 2 provider planned in Part 4B. People endpoints remain disabled. Sharing exposes place labels, tags and photo associations to everyone with gallery access. Restart the service after editing settings.

```sh
sudo systemctl is-active piphotos
curl -fsS http://127.0.0.1:8080/healthz
curl -fsS http://127.0.0.1:8080/api/status
curl -fsS http://127.0.0.1:8080/api/processing/status
```

Adjust the address for a custom port. Health can succeed before scanning finishes. Wait for the expected count, check a thumbnail and open a photo from a second device. With sharing enabled, compare the [aggregate map counts](../library-processing/08-production-results.md) with the pre-release baseline. A dataset upgrade may require fresh jobs. A frontend-only update should preserve coverage.

If checks fail, inspect [common problems](troubleshooting.md) and use the [rollback procedure](backup-and-rollback.md). Keep logs, backup paths and installation credentials out of version control.
