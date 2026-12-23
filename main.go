// Command piphotos is a lightweight photo server for a Raspberry Pi.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"piphotos/internal/api"
	"piphotos/internal/library"
	"piphotos/internal/processing"
	"piphotos/internal/storage"
	"piphotos/internal/thumbs"
	"piphotos/internal/web"
)

// rescanInterval picks up photos copied in over SCP or Syncthing.
const rescanInterval = 5 * time.Minute

// idleRescanAfter pauses periodic directory walks after this much HTTP
// inactivity outside the overnight window so external HDDs can spin down.
const idleRescanAfter = 10 * time.Minute

func envOr(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			log.Fatalf("%s: %v", key, err)
		}
		return n
	}
	return def
}

func main() {
	log.SetFlags(log.LstdFlags)
	var (
		photosDir    = flag.String("photos", envOr("PIPHOTOS_DIR", "./photos"), "folder containing originals; subfolders are albums (env PIPHOTOS_DIR)")
		cacheDir     = flag.String("cache", envOr("PIPHOTOS_CACHE", "./cache"), "thumbnail cache folder, safe to delete (env PIPHOTOS_CACHE)")
		addr         = flag.String("addr", envOr("PIPHOTOS_ADDR", ":8080"), "listen address (env PIPHOTOS_ADDR)")
		maxUploadMB  = flag.Int("max-upload-mb", envInt("PIPHOTOS_MAX_UPLOAD_MB", 50), "per-file upload limit in MB (env PIPHOTOS_MAX_UPLOAD_MB)")
		workers      = flag.Int("workers", envInt("PIPHOTOS_WORKERS", 1), "concurrent thumbnail jobs; keep at 1 on a 1 GB Pi (env PIPHOTOS_WORKERS)")
		backupStamp     = flag.String("backup-stamp", envOr("PIPHOTOS_BACKUP_STAMP", ""), "optional file whose mtime is the last backup time, shown in the header (env PIPHOTOS_BACKUP_STAMP)")
		storageRoot     = flag.String("storage-root", envOr("PIPHOTOS_STORAGE_ROOT", ""), "optional root directory for the Files drive browser (defaults to photos dir; env PIPHOTOS_STORAGE_ROOT)")
		pregen          = flag.Bool("pregen", envOr("PIPHOTOS_PREGEN", "true") == "true", "pre-generate small thumbnails in the background (env PIPHOTOS_PREGEN)")
		restoreState    = flag.String("restore-state", "", "restore a verified SQLite state snapshot into PIPHOTOS_STATE and exit")
		reclusterPeople = flag.Bool("recluster-people", false, "re-cluster unnamed suggested faces using centroid matching and exit")
	)
	flag.Parse()
	if *maxUploadMB < 1 {
		log.Fatal("-max-upload-mb must be at least 1")
	}

	// A soft heap limit keeps the GC aggressive on a 1 GB Pi. GOMEMLIMIT in
	// the environment still wins.
	if _, ok := os.LookupEnv("GOMEMLIMIT"); !ok {
		debug.SetMemoryLimit(160 << 20)
	}

	if *restoreState != "" {
		stateDir := envOr("PIPHOTOS_STATE", "/var/lib/piphotos/state")
		if err := processing.RestoreState(context.Background(), *restoreState, stateDir, *photosDir, *cacheDir); err != nil {
			log.Fatalf("restore state: %v", err)
		}
		log.Print("processing: state restored")
		return
	}
	if *reclusterPeople {
		stateDir := envOr("PIPHOTOS_STATE", "/var/lib/piphotos/state")
		threshold := 0.40
		if v := os.Getenv("PIPHOTOS_FACE_MATCH_THRESHOLD"); v != "" {
			parsed, err := strconv.ParseFloat(v, 64)
			if err != nil {
				log.Fatalf("PIPHOTOS_FACE_MATCH_THRESHOLD: %v", err)
			}
			threshold = parsed
		}
		minQuality := 0.80
		if v := os.Getenv("PIPHOTOS_FACE_MIN_QUALITY"); v != "" {
			parsed, err := strconv.ParseFloat(v, 64)
			if err != nil {
				log.Fatalf("PIPHOTOS_FACE_MIN_QUALITY: %v", err)
			}
			minQuality = parsed
		}
		clusters, merges, err := processing.ReclusterPeople(context.Background(), stateDir, *photosDir, *cacheDir, "", threshold, minQuality, 0.06)
		if err != nil {
			log.Fatalf("recluster people: %v", err)
		}
		log.Printf("processing: reclustered people clusters=%d merges=%d threshold=%.3f minQuality=%.2f", clusters, merges, threshold, minQuality)
		return
	}

	if err := run(*photosDir, *cacheDir, *addr, int64(*maxUploadMB)<<20, *workers, *backupStamp, *storageRoot, *pregen); err != nil {
		log.Fatal(err)
	}
}

func run(photosDir, cacheDir, addr string, maxUpload int64, workers int, backupStamp, storageRoot string, pregen bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	lib, err := library.New(photosDir, cacheDir)
	if err != nil {
		return fmt.Errorf("photos folder: %w", err)
	}
	th, err := thumbs.New(cacheDir, workers, func(p *library.Photo) (string, error) {
		return lib.Resolve(p.Path)
	})
	if err != nil {
		return fmt.Errorf("cache folder: %w", err)
	}
	th.Start(ctx)
	cfg, configErr := processing.ConfigFromEnv(cacheDir, pregen)
	processingStatus := func(context.Context) processing.Status {
		return processing.Status{Phase: "disabled", Jobs: []processing.JobCount{}, Storage: []processing.Volume{}}
	}
	var jobs *processing.Service
	if configErr == nil && cfg.Enabled {
		jobs, err = processing.Start(ctx, cfg, lib, processing.Preview{
			Version:  thumbs.SmallCacheVersion(),
			Ready:    th.BackgroundReady,
			Path:     func(p *library.Photo) string { return th.Path(p, thumbs.Small) },
			Generate: th.BackgroundWait,
			Busy:     th.ForegroundBusy,
			Expire:   th.Expire,
		})
		if err == nil {
			defer func() {
				stop()
				jobs.Close()
			}()
			processingStatus = jobs.Status
		}
	}
	if configErr != nil || err != nil {
		log.Print("processing: index_start_failed")
		processingStatus = func(context.Context) processing.Status {
			return processing.Status{Enabled: true, Degraded: true, Phase: "paused", PauseReason: "index-unavailable",
				Jobs: []processing.JobCount{}, Storage: []processing.Volume{}}
		}
	}
	if jobs == nil && pregen {
		lib.OnScan(th.Pregen)
	}

	stateDir := envOr("PIPHOTOS_STATE", "/var/lib/piphotos/state")
	srv := &api.Server{
		Lib:              lib,
		Thumbs:           th,
		MaxUpload:        maxUpload,
		BackupStamp:      backupStamp,
		ProcessingStatus: processingStatus,
		DrivePower:       func() []api.DrivePowerStatus { return readDrivePower(stateDir) },
		Web:              web.FS,
	}
	browseRoot := storageRoot
	if browseRoot == "" {
		browseRoot = lib.Root()
	}
	if sc, err := storage.New(browseRoot, lib.Root()); err == nil {
		srv.Storage = sc
	} else {
		log.Printf("storage: invalid PIPHOTOS_STORAGE_ROOT %q (%v); falling back to photos dir", browseRoot, err)
		if fallback, ferr := storage.New(lib.Root(), lib.Root()); ferr == nil {
			srv.Storage = fallback
		}
	}
	if jobs != nil {
		srv.Favorites = jobs.Favorites
		srv.SetFavorite = jobs.SetFavorite
		srv.OnTrash = jobs.MarkTrashed
		srv.OnPurgeTrash = jobs.DeletePhotos
	}
	if jobs != nil && os.Getenv("PIPHOTOS_MAP") == "true" {
		srv.LocationMap = jobs.LocationMap
	}
	if jobs != nil && os.Getenv("PIPHOTOS_TAGS") == "true" {
		srv.Tags = jobs.Tags
		srv.PhotoTags = jobs.PhotoTags
		srv.UpdatePhotoTag = jobs.UpdatePhotoTag
	}
	if jobs != nil && os.Getenv("PIPHOTOS_DUPLICATES") == "true" {
		srv.Duplicates = jobs.Duplicates
	}
	if jobs != nil && os.Getenv("PIPHOTOS_PEOPLE") == "true" {
		srv.People = jobs.People
		srv.Person = jobs.Person
		srv.UpdatePerson = jobs.UpdatePerson
		srv.UpdateFace = jobs.UpdateFace
		srv.FaceCrop = jobs.FaceCrop
		srv.PurgePeople = jobs.PurgePeople
	}
	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())
	lib.SetRescanAllowed(func() bool {
		idle := time.Since(time.Unix(0, lastActivity.Load()))
		return idle < idleRescanAfter || (jobs != nil && jobs.InNightWindow())
	})
	activityMiddleware := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/healthz" && r.URL.Path != "/api/drives/power" {
				now := time.Now().UnixNano()
				prev := lastActivity.Swap(now)
				if time.Duration(now-prev) >= idleRescanAfter {
					lib.Trigger()
				}
			}
			next.ServeHTTP(w, r)
		})
	}
	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           api.Logging(activityMiddleware(srv.Handler())),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	// Serve straight away; the first scan fills the index in the background
	// so /healthz answers even on a large library.
	go func() {
		start := time.Now()
		if err := lib.Scan(); err != nil {
			log.Printf("initial scan: %v", err)
			return
		}
		log.Printf("indexed %d photos in %v", len(lib.All()), time.Since(start).Round(time.Millisecond))
	}()
	go lib.Run(ctx, rescanInterval)

	errc := make(chan error, 1)
	go func() {
		log.Printf("piphotos listening on %s (photos %s, cache %s)", addr, lib.Root(), cacheDir)
		errc <- httpSrv.ListenAndServe()
	}()

	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		log.Print("shutting down")
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(sctx); err != nil {
			return fmt.Errorf("shutdown: %w", err)
		}
	}
	return nil
}

func readDrivePower(stateDir string) []api.DrivePowerStatus {
	if stateDir == "" {
		return nil
	}
	f, err := os.Open(filepath.Join(stateDir, "drive-power.json"))
	if err != nil {
		return nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 16<<10))
	if err != nil {
		return nil
	}
	var payload struct {
		UpdatedAt time.Time              `json:"updatedAt"`
		Drives    []api.DrivePowerStatus `json:"drives"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil
	}
	if payload.UpdatedAt.IsZero() || time.Since(payload.UpdatedAt) > 60*time.Second {
		return nil
	}
	return payload.Drives
}
