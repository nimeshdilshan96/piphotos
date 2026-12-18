# Backup and rollback

Original photos, private processing state and generated previews have different recovery needs. Back up the photo library independently. The thumbnail cache can be regenerated. Keep database snapshots private because they contain paths and precise coordinates.

## Before an upgrade

The following example runs on the Pi with the default state path and Python 3. Check free space and adapt paths to the installation. For a processing-disabled install without a database, save just the executable, unit and configuration. Include any local systemd drop-ins in the configuration backup.

```sh
sudo sh -eu <<'SH'
umask 077
backup=$(mktemp -d /var/backups/piphotos.XXXXXXXX)
echo "$backup"
cp -p /usr/local/bin/piphotos "$backup/binary"
cp -p /etc/systemd/system/piphotos.service "$backup/unit"
if test -f /etc/default/piphotos; then
  cp -p /etc/default/piphotos "$backup/settings"
fi
python3 - "$backup" <<'PY'
import sqlite3, sys
src = sqlite3.connect("file:/var/lib/piphotos/state/library.db?mode=ro", uri=True)
dst = sqlite3.connect(sys.argv[1] + "/library.db")
src.backup(dst)
if dst.execute("PRAGMA quick_check").fetchall() != [("ok",)]:
    raise SystemExit("Snapshot failed integrity check")
dst.close()
src.close()
PY
SH
```

Record the directory and release together. SQLite's backup API captures committed changes even when WAL is active. Copying only the live database file can miss recent transactions. For scheduled snapshots, configure `PIPHOTOS_STATE_BACKUP` on a private `0700` directory (for example `/mnt/nas_disk1/piphotos-backup` on an ext4 external drive, or separate storage) and check `backupAt` in processing status. To trigger and verify a snapshot immediately, create `backup-now` in the state directory. Keep a protected copy on separate storage and test restoration.

## Recover an existing service

1. Stop PiPhotos with `sudo systemctl stop piphotos`. Preserve the failed build, current configuration and entire current state directory, including journal files. Confirm the original photo drive is mounted.
2. Restore the known-good binary to /usr/local/bin/piphotos with mode 0755. Restore the matching unit and settings if changed. Run `sudo systemctl daemon-reload` after unit changes.
3. For compatible frontend rollbacks keep the current database. For an incompatible schema or damaged state, move the stopped state directory aside and restore a verified snapshot with `sudo -u piphotos /usr/local/bin/piphotos -restore-state <snapshot>` (or follow the [snapshot restore procedure](../../README.md#library-processing) for a manual copy). `-restore-state` checks schema and integrity, creates a `0700` state directory if needed, writes a `0600` `library.db` owned by `piphotos`, and refuses to overwrite an existing database or journal files. Reconcile newer edits from the preserved copy.
4. Run `sudo systemctl start piphotos` and repeat the [service checks](deployment.md#on-the-pi). Verify the gallery count, a known preview, processing status and map coverage. Keep recovery copies until the restored release is confirmed.

A processing snapshot cannot restore missing originals. A successful SQLite integrity check alone does not validate a full system restore.
