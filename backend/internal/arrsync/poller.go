package arrsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Subject412/dubarr/backend/internal/arr"
	"github.com/Subject412/dubarr/backend/internal/gate"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/secrets"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// DefaultInterval is the settled per-product *arr poll cadence (PLAN.md
// settled defaults: "arr sync manual + 5-min poll"; each options section
// defaults poll_interval_sec to 300). Tags and root folders ride the same
// pass, so an arr tag edit becomes visible to eligibility within that kind's
// interval — at most its configured value (ADR-0009). It is also the boot
// fallback for a kind whose options section is missing or invalid.
const DefaultInterval = 300 * time.Second

// arrKinds is the stable order the poll loop schedules and logs. One loop
// serves both products (Decision 5): only the per-kind timestamps differ.
var arrKinds = []string{string(arr.KindRadarr), string(arr.KindSonarr)}

// ErrMissingAPIKey reports an enabled instance whose API key is not in the
// secret store. The pass skips that instance and keeps its cache.
var ErrMissingAPIKey = errors.New("arrsync: arr instance has no API key")

// ErrSyncBusy reports that a pass (scheduled or manual) already owns the
// poller. A second pass is never queued: the caller gets this sentinel instead.
var ErrSyncBusy = errors.New("arrsync: a sync pass is already running")

// ErrPollerStopped rejects a trigger that arrives before Start or after Stop:
// shutdown wins, and there is no cancellable loop context to run a pass on.
var ErrPollerStopped = errors.New("arrsync: poller is stopped")

// maxSkipRetryDelay bounds how long a skipped scheduled tick waits before it
// re-attempts. A skipped tick used to wait a full interval, so an admin who
// repeatedly refreshed one kind could defer the other kind's pass forever.
const maxSkipRetryDelay = 30 * time.Second

// pollTicker abstracts time.Ticker so a test can drive the poll loop by hand
// instead of waiting out a real cadence.
type pollTicker interface {
	Chan() <-chan time.Time
	Reset(time.Duration)
	Stop()
}

// realTicker is the production pollTicker.
type realTicker struct{ ticker *time.Ticker }

func newRealTicker(d time.Duration) pollTicker { return realTicker{ticker: time.NewTicker(d)} }

func (t realTicker) Chan() <-chan time.Time { return t.ticker.C }
func (t realTicker) Reset(d time.Duration)  { t.ticker.Reset(d) }
func (t realTicker) Stop()                  { t.ticker.Stop() }

// syncFailureWriteTimeout bounds the detached health UPDATE: the write runs
// after a cancelled pass, so it needs its own short deadline instead of an
// unbounded context.
const syncFailureWriteTimeout = 5 * time.Second

// tagSource is the {apiBase}/tag read both products provide.
type tagSource interface {
	Tags(ctx context.Context) ([]arr.Tag, error)
}

// rootFolderSource is the {apiBase}/rootfolder read both products provide.
type rootFolderSource interface {
	RootFolders(ctx context.Context) ([]arr.RootFolder, error)
}

// RadarrSource is the Radarr read surface the poller needs; *arr.RadarrClient
// satisfies it.
type RadarrSource interface {
	tagSource
	rootFolderSource
	Movies(ctx context.Context) ([]arr.Movie, error)
}

// SonarrSource is the Sonarr read surface the poller needs; *arr.SonarrClient
// satisfies it.
type SonarrSource interface {
	tagSource
	rootFolderSource
	Series(ctx context.Context) ([]arr.Series, error)
	Episodes(ctx context.Context, seriesID int) ([]arr.Episode, error)
}

// LibraryStore is the persistence seam; *store.Store satisfies it.
type LibraryStore interface {
	ArrInstanceByKind(ctx context.Context, kind string) (store.ArrInstanceSyncRow, bool, error)
	SaveArrInstance(ctx context.Context, row store.ArrInstanceSyncRow) (int64, error)
	TouchArrInstanceSync(ctx context.Context, id int64) error
	// RecordArrInstanceSyncFailure stores why the last attempt failed,
	// leaving the last successful pass and the cached snapshot alone. The
	// cause must already be scrubbed of credentials (the arr clients do
	// that); the store redacts and caps it again before persisting.
	RecordArrInstanceSyncFailure(ctx context.Context, id int64, cause string) error
	SyncLibraryCache(ctx context.Context, instanceID int64, items []store.LibraryCacheItem) (store.LibrarySyncStats, error)
	// ReleaseHeldJobs promotes the held sync jobs the projection now finds
	// eligible. A pass is the epoch that refreshes the arr columns the gate
	// reads, so it is also the moment a held job may become runnable.
	ReleaseHeldJobs(ctx context.Context, nowEligible func(store.HeldJob) bool) (int, error)
	// DisableUnconfiguredArrInstances disables every instance kind absent from
	// the configured connections (#511). The pass owns `enabled`, so this is
	// what stops an in-flight pass from re-enabling a row just after its
	// connection was deleted.
	DisableUnconfiguredArrInstances(ctx context.Context, kinds []string) error
}

// SecretStore is the subset of secrets.Service the poller uses: read the
// configured key and re-encrypt it for arr_instances.
type SecretStore interface {
	Get(key string) (string, error)
	EncryptString(plaintext string) ([]byte, error)
	DecryptString(blob []byte) (string, error)
}

// Deps configure a Poller. Store, Settings and Secrets are required.
type Deps struct {
	Store    LibraryStore
	Settings *settings.Store
	Secrets  SecretStore
	// Interval seeds the wake cadence (the shorter of the two per-product
	// intervals); <= 0 selects DefaultInterval. It is only the boot value:
	// the running loop re-reads both options sections and applies an edit
	// without a restart. The composition root disables the poller instead of
	// starting a 0 interval.
	Interval time.Duration
	// Timeout bounds one arr HTTP request; 0 selects arr.DefaultTimeout.
	Timeout time.Duration
	// Logf reports pass decisions and failures at info. Nil means log.Printf.
	Logf func(format string, args ...any)
	// Debugf reports per-item detail (one line per cached row). Nil discards;
	// it must never be used for a decision, only for the "why" behind one.
	Debugf func(format string, args ...any)
	// NewRadarr/NewSonarr build the clients; nil uses the M2 arr clients.
	NewRadarr func(baseURL, apiKey string) (RadarrSource, error)
	NewSonarr func(baseURL, apiKey string) (SonarrSource, error)
	// AfterPass runs once after a completed pass (scheduled or manual). It is
	// where the queue retries its unmatched rows against the cache the pass
	// just refreshed. It returns nothing: a failure is the hook's to log and
	// must never fail the pass. Nil disables the hook.
	AfterPass func(context.Context)
}

// Stats summarises one pass. LibrarySyncStats is embedded so callers can add
// per-instance results.
type Stats struct {
	// Instances is how many enabled connections were attempted.
	Instances int
	// Failed is how many of them errored (their cache is untouched).
	Failed int
	store.LibrarySyncStats
}

// Poller runs library sync passes on the configured cadence.
type Poller struct {
	store    LibraryStore
	settings *settings.Store
	secrets  SecretStore
	// interval is the live wake cadence, guarded by mu: New seeds it from
	// Deps.Interval and the loop rewrites it whenever either options section
	// changes, so Interval() never reports the value captured at boot.
	interval time.Duration
	// kindIntervals is the last known-good cadence per arr kind. A missing,
	// unreadable or non-positive section leaves that kind's value untouched,
	// so one bad product never changes the other. Guarded by mu.
	kindIntervals map[string]time.Duration
	// lastPass records when each kind last ran a scheduled pass, so a wake
	// reads only the kinds whose own interval has elapsed. It is seeded to
	// the zero time in Start, so boot is a full pass. Manual Trigger never
	// advances it. Guarded by mu.
	lastPass map[string]time.Time
	timeout  time.Duration
	logf     func(format string, args ...any)
	debugf   func(format string, args ...any)
	radarr   func(baseURL, apiKey string) (RadarrSource, error)
	sonarr   func(baseURL, apiKey string) (SonarrSource, error)
	// afterPass is the post-pass hook (Deps.AfterPass), nil when disabled.
	afterPass func(context.Context)
	// newTicker builds the loop's ticker (newRealTicker in production). A test
	// replaces it before Start to drive the cadence by hand.
	newTicker func(time.Duration) pollTicker
	// now is the clock the loop uses for due decisions (time.Now in
	// production). A test replaces it before Start to advance the cadence
	// without waiting out an interval.
	now func() time.Time

	mu      sync.Mutex
	started bool
	stopped bool
	cancel  context.CancelFunc
	// runCtx is the loop's context (nil before Start). A manual pass runs on
	// it, not on the caller's request context, so Stop cancels the pass and
	// Wait drains it.
	runCtx context.Context
	// inFlight is the single pass slot shared by the loop and Trigger.
	inFlight bool
	wg       sync.WaitGroup
}

// New builds a Poller. It fails closed when a collaborator is missing so a
// mis-wired composition root is caught at boot.
func New(deps Deps) (*Poller, error) {
	if deps.Store == nil {
		return nil, errors.New("arrsync: library store is required")
	}
	if deps.Settings == nil {
		return nil, errors.New("arrsync: settings store is required")
	}
	if deps.Secrets == nil {
		return nil, errors.New("arrsync: secret store is required")
	}
	interval := deps.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	timeout := deps.Timeout
	if timeout <= 0 {
		timeout = arr.DefaultTimeout
	}
	logf := deps.Logf
	if logf == nil {
		logf = log.Printf
	}
	debugf := deps.Debugf
	if debugf == nil {
		debugf = func(string, ...any) {}
	}
	p := &Poller{
		store:    deps.Store,
		settings: deps.Settings,
		secrets:  deps.Secrets,
		interval: interval,
		kindIntervals: map[string]time.Duration{
			string(arr.KindRadarr): DefaultInterval,
			string(arr.KindSonarr): DefaultInterval,
		},
		timeout:   timeout,
		logf:      logf,
		debugf:    debugf,
		radarr:    deps.NewRadarr,
		sonarr:    deps.NewSonarr,
		afterPass: deps.AfterPass,
		newTicker: newRealTicker,
		now:       time.Now,
	}
	if p.radarr == nil {
		p.radarr = func(baseURL, apiKey string) (RadarrSource, error) {
			return arr.NewRadarrClient(baseURL, apiKey, timeout)
		}
	}
	if p.sonarr == nil {
		p.sonarr = func(baseURL, apiKey string) (SonarrSource, error) {
			return arr.NewSonarrClient(baseURL, apiKey, timeout)
		}
	}
	return p, nil
}

// Interval reports the current wake cadence: the shorter of the two per-product
// intervals the loop last read, so an operator's edit is reflected without a
// restart. It is read under the mutex because the loop goroutine writes it.
func (p *Poller) Interval() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.interval
}

// setInterval records the wake cadence the loop just applied.
func (p *Poller) setInterval(d time.Duration) {
	p.mu.Lock()
	p.interval = d
	p.mu.Unlock()
}

// kindInterval returns the last known-good cadence for one kind.
func (p *Poller) kindInterval(kind string) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.kindIntervals[kind]
}

// setKindInterval records one kind's cadence. The other kind is untouched.
func (p *Poller) setKindInterval(kind string, d time.Duration) {
	p.mu.Lock()
	p.kindIntervals[kind] = d
	p.mu.Unlock()
}

// wakeInterval is the shorter of the per-kind cadences, computed under the
// mutex. A zero total (only reachable before New seeded the map) falls back to
// DefaultInterval rather than a 0 ticker.
func (p *Poller) wakeInterval() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	var shortest time.Duration
	for _, kind := range arrKinds {
		d := p.kindIntervals[kind]
		if d <= 0 {
			continue
		}
		if shortest == 0 || d < shortest {
			shortest = d
		}
	}
	if shortest <= 0 {
		return DefaultInterval
	}
	return shortest
}

// dueKinds returns the kinds whose own cadence has elapsed since their last
// scheduled pass, in stable order. A kind whose lastPass is the zero time
// (Start) is always due, so boot is a full pass. It is read under the mutex
// because the loop goroutine writes lastPass.
func (p *Poller) dueKinds(now time.Time) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	due := make([]string, 0, len(arrKinds))
	for _, kind := range arrKinds {
		every := p.kindIntervals[kind]
		if every <= 0 {
			continue
		}
		if !now.Before(p.lastPass[kind].Add(every)) {
			due = append(due, kind)
		}
	}
	return due
}

// markPassed records that a scheduled pass ran for these kinds at now. Only a
// scheduled pass calls it: a manual Trigger leaves both schedules exactly
// where they were.
func (p *Poller) markPassed(kinds []string, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, kind := range kinds {
		p.lastPass[kind] = now
	}
}

// HasEnabledInstance reports whether arr.connections holds at least one enabled
// instance with a base URL, i.e. whether a pass has anything to do. It lets the
// library API tell "no instance configured" from "poller running, nothing
// enabled". An unreadable section reports true so the caller surfaces the real
// error instead of claiming no instance exists.
func (p *Poller) HasEnabledInstance(ctx context.Context) bool {
	conns, err := p.connections(ctx)
	if err != nil {
		return true
	}
	for _, conn := range conns {
		if conn.Enabled && strings.TrimSpace(conn.BaseURL) != "" {
			return true
		}
	}
	return false
}

// Sync performs one pass over every enabled connection. It returns the
// aggregated stats and a joined error; a failing instance never stops the rest
// and never touches its own previous cache rows.
func (p *Poller) Sync(ctx context.Context) (Stats, error) {
	return p.syncKind(ctx, "")
}

// syncKind is Sync restricted to one instance kind ("" = all). Both the
// scheduled loop and a manual Trigger go through it, so a manual pass records
// health exactly like a scheduled one.
func (p *Poller) syncKind(ctx context.Context, kind string) (Stats, error) {
	rule, err := p.gateRule(ctx)
	if err != nil {
		return Stats{}, err
	}
	conns, err := p.connections(ctx)
	if err != nil {
		return Stats{}, err
	}

	// Reconcile the instance rows to the configured section before selecting:
	// a kind absent from arr.connections belongs to a removed connection, so
	// its row is disabled before this pass can re-enable it. A configured but
	// operator-disabled kind is still configured and is left alone — its
	// ensureInstance writes the row's enabled value when it runs (#511).
	configuredKinds := make([]string, 0, len(conns))
	for _, conn := range conns {
		configuredKinds = append(configuredKinds, conn.Kind)
	}
	if err := p.store.DisableUnconfiguredArrInstances(ctx, configuredKinds); err != nil {
		// A maintenance write must not abort the pass: the selection below
		// still only contacts configured kinds, so the library stays correct.
		p.logf("arrsync: reconcile arr instances: %v", err)
	}

	// Select first so the start line can name how many instances the pass will
	// contact; the loop below must then visit exactly that set, in order.
	selected := make([]settings.ArrConnection, 0, len(conns))
	for _, conn := range conns {
		if !conn.Enabled || strings.TrimSpace(conn.BaseURL) == "" {
			continue
		}
		if kind != "" && conn.Kind != kind {
			continue
		}
		selected = append(selected, conn)
	}

	label := kindOrAll(kind)
	p.logf("arrsync: %s refresh pass started: %d instance(s)", label, len(selected))

	var stats Stats
	var errs []error
	for _, conn := range selected {
		stats.Instances++
		if err := p.syncInstance(ctx, rule, conn, &stats); err != nil {
			stats.Failed++
			errs = append(errs, err)
			p.logf("arrsync: %s: %v", conn.Kind, err)
		}
	}
	p.logf("arrsync: %s refresh pass finished: %d item(s) (%d inserted, %d updated, %d unchanged, %d deleted), %d instance(s), %d failed",
		label, stats.Inserted+stats.Updated+stats.Unchanged+stats.Deleted,
		stats.Inserted, stats.Updated, stats.Unchanged, stats.Deleted, stats.Instances, stats.Failed)
	return stats, errors.Join(errs...)
}

// syncInstance lists and caches one connection. A panic is contained here so
// one broken instance cannot abort the pass, and any failure is recorded as
// sync health so the Library screen can show why the last attempt failed
// without losing the previous snapshot.
func (p *Poller) syncInstance(ctx context.Context, rule gate.Rule, conn settings.ArrConnection, stats *Stats) (err error) {
	// Resolve the instance id BEFORE anything that can fail: the most common
	// failure (a missing or unreadable API key) happens before ensureInstance
	// runs, and without an id the health write below would be skipped,
	// leaving a stale green row forever. A missing row or a failed lookup is
	// not itself a pass error — ensureInstance still reports the real cause —
	// but it is logged so a silent skip is visible.
	var instanceID int64
	if row, ok, lerr := p.store.ArrInstanceByKind(ctx, conn.Kind); lerr != nil {
		p.logf("arrsync: %s: look up arr instance for health: %v", conn.Kind, lerr)
	} else if !ok {
		p.logf("arrsync: %s: no arr_instances row yet, a failure cannot be recorded", conn.Kind)
	} else {
		instanceID = row.ID
	}
	// Declared before the recover, so it runs after it and sees the final
	// error (including a recovered panic). Health is written on a context
	// detached from cancellation, because the pass may already be aborted,
	// but bounded: a shutting-down process must not hang on the UPDATE.
	defer func() {
		if err == nil || instanceID <= 0 {
			return
		}
		// A graceful shutdown cancels ctx mid-pass. That is not a sync
		// failure, so health stays untouched instead of turning the
		// instance red until the next pass. A genuine per-request timeout
		// (context.DeadlineExceeded) is a different sentinel and is still
		// recorded as a failure.
		if errors.Is(err, context.Canceled) {
			p.logf("arrsync: %s: pass cancelled, health left unchanged: %v", conn.Kind, err)
			return
		}
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), syncFailureWriteTimeout)
		defer cancel()
		if ferr := p.store.RecordArrInstanceSyncFailure(writeCtx, instanceID, err.Error()); ferr != nil {
			p.logf("arrsync: %s: record sync failure: %v", conn.Kind, ferr)
		}
	}()
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("arrsync: %s sync panic: %v", conn.Kind, r)
		}
	}()

	apiKey, err := p.secrets.Get(secretKey(conn.Kind))
	if err != nil {
		if errors.Is(err, secrets.ErrNotFound) {
			return fmt.Errorf("%w: %s", ErrMissingAPIKey, conn.Kind)
		}
		return fmt.Errorf("arrsync: read %s API key: %w", conn.Kind, err)
	}

	instanceID, err = p.ensureInstance(ctx, conn, apiKey)
	if err != nil {
		return err
	}

	items, err := p.listItems(ctx, conn, apiKey, rule)
	if err != nil {
		return err
	}

	stats2, err := p.store.SyncLibraryCache(ctx, instanceID, items)
	if err != nil {
		return err
	}
	stats.Add(stats2)
	if err := p.store.TouchArrInstanceSync(ctx, instanceID); err != nil {
		return err
	}
	p.logf("arrsync: %s: pass finished: %d inserted, %d updated, %d unchanged, %d deleted",
		conn.Kind, stats2.Inserted, stats2.Updated, stats2.Unchanged, stats2.Deleted)
	return nil
}

// ensureInstance returns the arr_instances id for conn, creating or updating the
// row so arr_library_cache's foreign key always resolves. The stored key is
// re-encrypted only when it actually differs, so a stable key does not rewrite
// the row on every pass.
func (p *Poller) ensureInstance(ctx context.Context, conn settings.ArrConnection, apiKey string) (int64, error) {
	row, ok, err := p.store.ArrInstanceByKind(ctx, conn.Kind)
	if err != nil {
		return 0, err
	}
	if !ok {
		enc, err := p.secrets.EncryptString(apiKey)
		if err != nil {
			return 0, fmt.Errorf("arrsync: encrypt %s API key: %w", conn.Kind, err)
		}
		return p.store.SaveArrInstance(ctx, store.ArrInstanceSyncRow{
			Name:        displayName(conn.Kind),
			Kind:        conn.Kind,
			BaseURL:     conn.BaseURL,
			APIKeyEnc:   enc,
			APIKeyLast4: secrets.Last4(apiKey),
			Enabled:     true,
		})
	}

	changed := false
	if strings.TrimSpace(row.Name) == "" {
		row.Name = displayName(conn.Kind)
		changed = true
	}
	if row.BaseURL != conn.BaseURL {
		row.BaseURL = conn.BaseURL
		changed = true
	}
	if !row.Enabled {
		// settings arr.connections is the operator's switch; a cached row
		// must follow it so M5-4 rescans are not skipped as "disabled".
		row.Enabled = true
		changed = true
	}
	if plain, derr := p.secrets.DecryptString(row.APIKeyEnc); derr != nil || plain != apiKey {
		enc, eerr := p.secrets.EncryptString(apiKey)
		if eerr != nil {
			return 0, fmt.Errorf("arrsync: encrypt %s API key: %w", conn.Kind, eerr)
		}
		row.APIKeyEnc = enc
		row.APIKeyLast4 = secrets.Last4(apiKey)
		changed = true
	}
	if !changed {
		return row.ID, nil
	}
	return p.store.SaveArrInstance(ctx, row)
}

// seriesMonitored takes the series' monitored flag once, as the pointer every
// episode row of that series carries. The row's own Monitored is the episode's
// flag; migration 0015 separated the two levels so a series toggle and an
// episode toggle are never read as the same fact.
func seriesMonitored(show arr.Series) *bool {
	return &show.Monitored
}

// listItems lists one instance and turns it into cache items.
func (p *Poller) listItems(ctx context.Context, conn settings.ArrConnection, apiKey string, rule gate.Rule) ([]store.LibraryCacheItem, error) {
	// mirrorIMDBID is the only way an arr imdb id reaches the cache. arr's
	// imdbId is "tt" plus digits, so a value carrying a path separator is
	// dropped: an id is substituted into a naming template, and a template
	// must never be able to write outside the media folder. The warning is
	// once per pass rather than once per row, so a broken instance cannot
	// flood the log. The value it quotes is cut to imdbIDLogLimit bytes (on a
	// rune boundary) because the operator pastes that line into an issue and a
	// junk id can be a whole path.
	var imdbWarned bool
	mirrorIMDBID := func(id string) string {
		id = strings.TrimSpace(id)
		if id != "" && strings.ContainsAny(id, `/\`) {
			if !imdbWarned {
				p.debugf("arrsync: dropping an imdb id containing a path separator (first: %q)",
					clipForLog(id, imdbIDLogLimit))
				imdbWarned = true
			}
			return ""
		}
		return id
	}

	switch conn.Kind {
	case "radarr":
		client, err := p.radarr(conn.BaseURL, apiKey)
		if err != nil {
			return nil, fmt.Errorf("arrsync: %w", err)
		}
		// A failed tag/root-folder read fails the instance so the previous
		// snapshot stays; caching empty metadata would silently change
		// eligibility once the gate consumes it (ADR-0009).
		labels, roots, err := p.arrMetadata(ctx, client, conn.Kind)
		if err != nil {
			return nil, err
		}
		movies, err := client.Movies(ctx)
		if err != nil {
			return nil, fmt.Errorf("arrsync: list radarr movies: %w", err)
		}
		items := make([]store.LibraryCacheItem, 0, len(movies))
		for _, movie := range movies {
			target := ""
			// The file's languages go with the file: a fileless movie keeps
			// an empty list, never the codes of a file that is gone.
			languages := []string{}
			if movie.HasFile && movie.MovieFile != nil {
				target = movie.MovieFile.Path
				languages = movie.MovieFile.MediaInfo.AudioLanguageCodes()
			}
			arrIDs, arrLabels := resolveArrTags(movie.Tags, labels)
			root := rootFolderFor(movie.Path, roots)
			status, matches := classifyTarget(rule, target, gate.ArrMetadata{
				Found:      true,
				Tags:       arrLabels,
				RootFolder: root,
			})
			p.debugf("arrsync: radarr cache row movie/%d %q target=%q root=%q tags=%v gate=%s (matched=%t)",
				movie.ID, movie.Title, target, root, arrLabels, status, matches)
			items = append(items, store.LibraryCacheItem{
				MediaType:            "movie",
				ExternalItemID:       int64(movie.ID),
				TMDBID:               int64(movie.TmdbID),
				IMDBID:               mirrorIMDBID(movie.ImdbID),
				Title:                movie.Title,
				TitleSlug:            movie.TitleSlug,
				OriginalTitle:        movie.OriginalTitle,
				OriginalLanguageISO2: probe.ISO639_1(movie.OriginalLanguage.Name),
				Year:                 movie.Year,
				AudioLanguages:       languages,
				Monitored:            movie.Monitored,
				MediaFolderPath:      movie.Path,
				RootFolderPath:       root,
				ArrTagIDs:            arrIDs,
				ArrTagLabels:         arrLabels,
				TargetFilePath:       target,
				MatchesTargetTags:    matches,
				EligibilityStatus:    status,
			})
		}
		return items, nil
	case "sonarr":
		client, err := p.sonarr(conn.BaseURL, apiKey)
		if err != nil {
			return nil, fmt.Errorf("arrsync: %w", err)
		}
		labels, roots, err := p.arrMetadata(ctx, client, conn.Kind)
		if err != nil {
			return nil, err
		}
		series, err := client.Series(ctx)
		if err != nil {
			return nil, fmt.Errorf("arrsync: list sonarr series: %w", err)
		}
		items := make([]store.LibraryCacheItem, 0, len(series))
		for _, show := range series {
			episodes, err := client.Episodes(ctx, show.ID)
			if err != nil {
				// Never delete a series' cache on a partial listing: abort the
				// whole instance so its snapshot stays the previous one.
				return nil, fmt.Errorf("arrsync: list sonarr episodes for series %d: %w", show.ID, err)
			}
			lang := probe.ISO639_1(show.OriginalLanguage.Name)
			// Sonarr tags live on the series; episodes inherit them.
			arrIDs, arrLabels := resolveArrTags(show.Tags, labels)
			root := rootFolderFor(show.Path, roots)
			showMonitored := seriesMonitored(show)
			for _, episode := range episodes {
				target := ""
				languages := []string{}
				if episode.HasFile && episode.EpisodeFile != nil {
					target = episode.EpisodeFile.Path
					languages = episode.EpisodeFile.MediaInfo.AudioLanguageCodes()
				}
				status, matches := classifyTarget(rule, target, gate.ArrMetadata{
					Found:      true,
					Tags:       arrLabels,
					RootFolder: root,
				})
				season, number := episode.SeasonNumber, episode.EpisodeNumber
				p.debugf("arrsync: sonarr cache row episode/%d %q S%02dE%02d target=%q root=%q tags=%v gate=%s (matched=%t)",
					episode.ID, show.Title, season, number, target, root, arrLabels, status, matches)
				items = append(items, store.LibraryCacheItem{
					MediaType:            "episode",
					ExternalItemID:       int64(episode.ID),
					SeriesID:             int64(show.ID),
					TVDBID:               int64(show.TvdbID),
					IMDBID:               mirrorIMDBID(show.ImdbID),
					Title:                show.Title,
					TitleSlug:            show.TitleSlug,
					OriginalTitle:        show.OriginalTitle,
					OriginalLanguageISO2: lang,
					Year:                 show.Year,
					AudioLanguages:       languages,
					// Two levels, two columns: the episode's own flag and
					// the series' alongside it. Storing the series flag as
					// the episode's made every unmonitored special count as
					// monitored (migration 0015).
					Monitored:         episode.Monitored,
					SeriesMonitored:   showMonitored,
					SeasonNumber:      &season,
					EpisodeNumber:     &number,
					EpisodeTitle:      episode.Title,
					MediaFolderPath:   show.Path,
					RootFolderPath:    root,
					ArrTagIDs:         arrIDs,
					ArrTagLabels:      arrLabels,
					TargetFilePath:    target,
					MatchesTargetTags: matches,
					EligibilityStatus: status,
				})
			}
		}
		return items, nil
	default:
		return nil, fmt.Errorf("arrsync: unknown arr kind %q", conn.Kind)
	}
}

// arrMetadataSource is what one pass needs beyond the library listing.
type arrMetadataSource interface {
	tagSource
	rootFolderSource
}

// arrMetadata reads the instance's tag list and root folders for one pass. Tags
// are resolved to labels here, next to the library listing, so a label rename
// or deletion is reflected by the same sync that refreshes the items.
func (p *Poller) arrMetadata(ctx context.Context, src arrMetadataSource, kind string) (map[int]string, []arr.RootFolder, error) {
	tags, err := src.Tags(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("arrsync: list %s tags: %w", kind, err)
	}
	roots, err := src.RootFolders(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("arrsync: list %s root folders: %w", kind, err)
	}
	return tagLabels(tags), roots, nil
}

// tagLabels indexes one instance's tags by id.
func tagLabels(tags []arr.Tag) map[int]string {
	out := make(map[int]string, len(tags))
	for _, tag := range tags {
		out[int(tag.ID)] = tag.Label
	}
	return out
}

// resolveArrTags turns arr tag ids into a paired id/label snapshot. Ids the
// instance no longer lists are dropped: keeping an unresolvable id would record
// a tag that no longer exists, and ADR-0009 matches by label.
func resolveArrTags(ids []int, labels map[int]string) ([]int64, []string) {
	tagIDs := make([]int64, 0, len(ids))
	tagLabels := make([]string, 0, len(ids))
	for _, id := range ids {
		label, ok := labels[id]
		if !ok {
			continue
		}
		tagIDs = append(tagIDs, int64(id))
		tagLabels = append(tagLabels, label)
	}
	return tagIDs, tagLabels
}

// rootFolderFor picks the longest configured root folder containing
// mediaFolder (canonical arr path, ADR-0009). Paths are compared as arr
// reports them, so a root with a trailing slash still matches.
func rootFolderFor(mediaFolder string, roots []arr.RootFolder) string {
	best := ""
	for _, root := range roots {
		path := strings.TrimRight(root.Path, "/")
		if path == "" {
			continue
		}
		if mediaFolder == path || strings.HasPrefix(mediaFolder, path+"/") {
			if len(path) > len(best) {
				best = path
			}
		}
	}
	return best
}

// connections reads settings arr.connections.
func (p *Poller) connections(ctx context.Context) ([]settings.ArrConnection, error) {
	raw, ok, err := p.settings.Get(ctx, settings.KeyArrConnections)
	if err != nil {
		return nil, fmt.Errorf("arrsync: read %s: %w", settings.KeyArrConnections, err)
	}
	if !ok {
		return nil, nil
	}
	var conns settings.ArrConnections
	if err := json.Unmarshal(raw, &conns); err != nil {
		return nil, fmt.Errorf("arrsync: decode %s: %w", settings.KeyArrConnections, err)
	}
	return conns.Instances, nil
}

// gateRule reads settings target.tag_filter, falling back to the seeded default
// when the section is absent.
func (p *Poller) gateRule(ctx context.Context) (gate.Rule, error) {
	raw, ok, err := p.settings.Get(ctx, settings.KeyTargetTagFilter)
	if err != nil {
		return gate.Rule{}, fmt.Errorf("arrsync: read %s: %w", settings.KeyTargetTagFilter, err)
	}
	if !ok {
		tf, _ := settings.Defaults("")[settings.KeyTargetTagFilter].(settings.TargetTagFilter)
		return gate.RuleFromTagFilter(tf), nil
	}
	var tf settings.TargetTagFilter
	if err := json.Unmarshal(raw, &tf); err != nil {
		return gate.Rule{}, fmt.Errorf("arrsync: decode %s: %w", settings.KeyTargetTagFilter, err)
	}
	return gate.RuleFromTagFilter(tf), nil
}

// pollIntervalRead is one product's cadence read. found is false when the
// section has no row and no legacy seed: nothing was configured, so the loop
// keeps its previous cadence for that kind. err reports an unreadable or
// undecodable section; a present but non-positive interval is returned
// verbatim and rejected by the caller.
type pollIntervalRead struct {
	kind     string
	key      string
	interval time.Duration
	found    bool
	err      error
}

// readPollIntervals reads both per-product options sections, one kind at a
// time, so a bad Radarr row can neither fail nor change Sonarr. The returned
// value is the stored interval verbatim (a non-positive one included); the
// caller owns keeping the previous cadence.
func (p *Poller) readPollIntervals(ctx context.Context) []pollIntervalRead {
	return []pollIntervalRead{
		p.readPollInterval(ctx, string(arr.KindRadarr), settings.KeyArrRadarrOptions),
		p.readPollInterval(ctx, string(arr.KindSonarr), settings.KeyArrSonarrOptions),
	}
}

// readPollInterval reads one product's options section.
func (p *Poller) readPollInterval(ctx context.Context, kind, key string) pollIntervalRead {
	read := pollIntervalRead{kind: kind, key: key}
	raw, ok, err := p.settings.Get(ctx, key)
	if err != nil {
		read.err = fmt.Errorf("arrsync: read %s: %w", key, err)
		return read
	}
	if !ok {
		return read
	}
	read.found = true
	var secs int
	switch key {
	case settings.KeyArrRadarrOptions:
		var opts settings.ArrRadarrOptions
		if err := json.Unmarshal(raw, &opts); err != nil {
			read.err = fmt.Errorf("arrsync: decode %s: %w", key, err)
			return read
		}
		secs = opts.PollIntervalSec
	case settings.KeyArrSonarrOptions:
		var opts settings.ArrSonarrOptions
		if err := json.Unmarshal(raw, &opts); err != nil {
			read.err = fmt.Errorf("arrsync: decode %s: %w", key, err)
			return read
		}
		secs = opts.PollIntervalSec
	}
	read.interval = time.Duration(secs) * time.Second
	return read
}

// applyPollIntervals re-reads both products' cadences and folds the valid ones
// into the last known-good map. A missing, unreadable or non-positive section
// is logged once per continuous problem (naming the section) and leaves that
// kind's previous cadence. It returns the wake cadence: the shorter of the two,
// so the loop's timer is never slower than the fastest product.
func (p *Poller) applyPollIntervals(ctx context.Context, warned map[string]string) time.Duration {
	for _, read := range p.readPollIntervals(ctx) {
		prev := p.kindInterval(read.kind)
		switch {
		case read.err != nil:
			if warned[read.kind] != "read" {
				p.logf("%v (keeping the %v %s poll interval)", read.err, prev, read.kind)
				warned[read.kind] = "read"
			}
		case !read.found:
			if warned[read.kind] != "absent" {
				p.logf("arrsync: %s section is not configured (keeping the %v %s poll interval)",
					read.key, prev, read.kind)
				warned[read.kind] = "absent"
			}
		case read.interval <= 0:
			if warned[read.kind] != "value" {
				p.logf("arrsync: %s poll_interval_sec is not positive (%d s), keeping the %v %s poll interval",
					read.key, int(read.interval/time.Second), prev, read.kind)
				warned[read.kind] = "value"
			}
		default:
			warned[read.kind] = ""
			p.setKindInterval(read.kind, read.interval)
		}
	}
	return p.wakeInterval()
}

// Start launches the poll loop. The first wake runs both kinds immediately,
// then each kind runs at its own interval. It is idempotent and a no-op after
// Stop.
func (p *Poller) Start(ctx context.Context) {
	p.mu.Lock()
	if p.started || p.stopped {
		p.mu.Unlock()
		return
	}
	p.started = true
	ctx, cancel := context.WithCancel(ctx)
	p.cancel = cancel
	p.runCtx = ctx
	// Seeded to the zero time, so the first wake has every kind due: boot is a
	// full pass (a restart behaves the same). Only scheduled passes advance it.
	p.lastPass = map[string]time.Time{
		string(arr.KindRadarr): {},
		string(arr.KindSonarr): {},
	}
	p.wg.Add(1)
	p.mu.Unlock()

	go func() {
		defer p.wg.Done()
		p.run(ctx)
	}()
}

// run wakes once immediately and then at the shorter of the two configured
// intervals. Both options sections are re-read before every wake, so a saved
// interval applies without a restart and each kind is read only once its own
// cadence has elapsed; the ticker is rebuilt only when the shorter value
// actually moves. A bad value or a failed read keeps that kind's last
// known-good cadence — the supervisor, not the loop, owns "disabled" — and is
// reported once per continuous problem instead of once per tick.
func (p *Poller) run(ctx context.Context) {
	interval := p.Interval()
	if interval <= 0 {
		// Defensive: New never returns a non-positive interval, but a 0
		// ticker would panic and kill the process.
		return
	}
	ticker := p.newTicker(interval)
	defer ticker.Stop()

	// retry carries a skipped pass back to the loop after a short delay
	// instead of making it wait a whole interval. It is buffered and the
	// timer below is reused, so repeated skips never stack up.
	retry := make(chan struct{}, 1)
	var retryTimer *time.Timer
	defer func() {
		if retryTimer != nil {
			retryTimer.Stop()
		}
	}()
	retryIn := func(delay time.Duration) {
		if retryTimer == nil {
			retryTimer = time.AfterFunc(delay, func() {
				// A timer that fires while Stop is running must not keep
				// the pass alive: the loop has already left.
				if ctx.Err() != nil {
					return
				}
				select {
				case retry <- struct{}{}:
				default:
				}
			})
			return
		}
		retryTimer.Reset(delay)
	}
	clearRetry := func() {
		if retryTimer != nil {
			retryTimer.Stop()
		}
		// A retry that already fired must not spin the loop into one extra
		// immediate pass.
		select {
		case <-retry:
		default:
		}
	}

	// warned remembers which settings problem was already reported per kind,
	// so a persistently bad section logs once rather than on every tick.
	warned := map[string]string{}

	now := p.now()
	for {
		if ctx.Err() != nil {
			// Shutting down: no cadence to apply and no retry to schedule,
			// and a cancelled context would only turn the read below into a
			// spurious settings error.
			return
		}
		// Re-read both cadences before every wake: the arr cards' edits must
		// take effect on the running loop. The ticker is reset only when the
		// shorter value moved, never on an unchanged tick.
		if next := p.applyPollIntervals(ctx, warned); next != interval {
			interval = next
			p.setInterval(next)
			ticker.Reset(next)
			p.logf("arrsync: poll interval is now %v", next)
		}
		if ctx.Err() != nil {
			return
		}

		// Only the kinds whose own interval has elapsed run. An empty due set
		// takes no pass slot and arms no retry: a wake that skips a kind must
		// touch nothing of it.
		due := p.dueKinds(now)
		ran := false
		if len(due) > 0 {
			ran = p.syncPass(ctx, due...)
			if ran {
				p.markPassed(due, now)
			}
		}
		if ctx.Err() != nil {
			return
		}
		switch {
		case len(due) == 0:
			// Nothing due; any pending retry is left alone (it will re-check).
		case ran:
			clearRetry()
		default:
			// Due but the single slot is owned by a manual pass: re-attempt
			// shortly rather than waiting the whole interval.
			retryIn(min(interval, maxSkipRetryDelay))
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.Chan():
			now = p.now()
		case <-retry:
			now = p.now()
		}
	}
}

// syncPass runs one scheduled pass over the given kinds, swallowing panics:
// the loop must outlive a broken pass. Errors are already logged per instance
// by syncKind. An empty kind set is a no-op and takes no slot, so a wake with
// nothing due cannot hold the operator's refresh out.
//
// A pass is exclusive. When a manual Trigger already owns the slot this tick
// is skipped rather than queued: the caller re-attempts shortly instead of
// waiting the full interval, so one busy kind cannot starve the others, and
// the two passes can never race on the same cache rows. The return value
// reports whether the pass actually ran.
//
// The after-pass hook runs AFTER the slot is released. It can spend a bounded
// couple of minutes retrying queue matches, and the slot is what the Library
// screen reads as "Syncing" and what POST /api/library/refresh answers 409
// busy on: the operator must be able to start a pass while the retry runs.
func (p *Poller) syncPass(ctx context.Context, kinds ...string) bool {
	if len(kinds) == 0 {
		return false
	}
	if !p.beginPass() {
		p.logf("arrsync: debug: skipping scheduled pass, a sync pass is already running")
		return false
	}
	// released records that the slot was handed back explicitly below. A
	// panic before that point still has to release it, or every later pass
	// would skip as busy for the life of the process.
	released := false
	defer func() {
		if r := recover(); r != nil {
			p.logf("arrsync: pass panic: %v", r)
		}
		if !released {
			p.endPass()
		}
	}()
	for _, kind := range kinds {
		_, _ = p.syncKind(ctx, kind)
	}
	// A pass is the epoch the gate cares about: the cache rows (and the tags on
	// them) have just been refreshed, so every held job is re-projected against
	// what the pass wrote. Release is idempotent and cheap; the projection never
	// promotes a forced job and never re-holds a queued one.
	p.releaseHeld(ctx)
	p.endPass()
	released = true
	p.runAfterPass(ctx)
	return true
}

// releaseHeld promotes every held sync job whose target passes the gate now.
//
// It is the same projection the store applies at boot and after a rescan: the
// held reason is a snapshot of an old verdict, and this is where an arr tag
// edit turns into a runnable job. A settings or store failure is logged and
// swallowed — a failed projection must not fail the pass that just succeeded,
// and the next epoch retries.
func (p *Poller) releaseHeld(ctx context.Context) {
	rule, err := p.gateRule(ctx)
	if err != nil {
		p.logf("arrsync: release held sync jobs: %v", err)
		return
	}
	n, err := p.store.ReleaseHeldJobs(ctx, HeldEligible(rule))
	if err != nil {
		p.logf("arrsync: release held sync jobs: %v", err)
		return
	}
	if n > 0 {
		p.logf("arrsync: released %d held sync job(s) whose target is now eligible", n)
	}
}

// afterPassTimeout bounds the post-pass hook. The hook may call arr once per
// configured kind for up to the queue's row cap. The pass slot is released
// before it runs, so a slow instance no longer makes a later pass skip as busy,
// but a bound still keeps shutdown short: the manual pass goroutine waits for
// the hook and Stop drains that goroutine. Exceeding it is not a failure: the
// queue retries the remaining rows on the next pass.
const afterPassTimeout = 2 * time.Minute

// runAfterPass invokes Deps.AfterPass after a completed pass, guarded so a
// panicking or slow hook can neither kill the loop nor hang the pass goroutine
// indefinitely. The hook returns no error by design, so this only logs; it
// never contributes to the pass result.
func (p *Poller) runAfterPass(ctx context.Context) {
	if p.afterPass == nil || ctx.Err() != nil {
		return
	}
	hookCtx, cancel := context.WithTimeout(ctx, afterPassTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			p.logf("arrsync: after-pass hook panic: %v", r)
		}
	}()
	p.afterPass(hookCtx)
}

// HeldEligible is the eligibility projection every release point passes to
// store.ReleaseHeldJobs: the gate verdict on the target the job recorded, using
// the arr columns the store joined for it (a missing arr row fails closed when
// the arr source is active). The poller's pass and the boot release share this
// one projection, so neither epoch can disagree with the other (the rescan route
// applies the same gate on the row it just re-read).
func HeldEligible(rule gate.Rule) func(store.HeldJob) bool {
	return func(job store.HeldJob) bool {
		return rule.EligiblePath(job.TargetVideoPath, gate.ArrMetadata{
			Found:      job.HasArrRow,
			Tags:       job.ArrTags,
			RootFolder: job.ArrRootFolder,
		})
	}
}

// beginPass takes the poller's single pass slot. false means a pass already
// owns it, so the caller skips instead of queueing.
func (p *Poller) beginPass() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inFlight {
		return false
	}
	p.inFlight = true
	return true
}

// endPass releases the slot. It must run exactly once per successful
// beginPass or per Trigger.
func (p *Poller) endPass() {
	p.mu.Lock()
	p.inFlight = false
	p.mu.Unlock()
}

// Syncing reports whether a scheduled or manual pass currently owns the single
// pass slot. The library health endpoint reads it so the screen can show
// "Syncing" instead of a stale "Never synced" while a pass is still running.
// It takes the same mutex beginPass/endPass/Trigger use, so the answer cannot
// race the slot.
func (p *Poller) Syncing() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inFlight
}

// Trigger starts one manual pass over a single instance kind ("" = every
// enabled connection) and returns immediately; the pass runs in a detached
// goroutine on the poller's own context, so Stop cancels it and Wait drains it.
//
// The slot is shared with the scheduled loop: a manual pass makes the loop
// skip its tick, and a Trigger while any pass runs reports ErrSyncBusy instead
// of queueing. A poller that has not been started (or has been stopped)
// refuses with ErrPollerStopped: there is no cancellable loop context, so the
// pass could never be drained.
func (p *Poller) Trigger(ctx context.Context, kind string) error {
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return ErrPollerStopped
	}
	if p.inFlight {
		p.mu.Unlock()
		return ErrSyncBusy
	}
	runCtx := p.runCtx
	if runCtx == nil {
		// Not started yet (or never Start-ed): a pass on a background
		// context could not be cancelled by Stop, so refuse instead.
		p.mu.Unlock()
		return ErrPollerStopped
	}
	p.inFlight = true
	// Add under the same lock Stop takes before Wait, so a trigger racing a
	// shutdown is either drained or refused — never a stray goroutine.
	p.wg.Add(1)
	p.mu.Unlock()

	go func() {
		defer p.wg.Done()
		released := false
		defer func() {
			if r := recover(); r != nil {
				p.logf("arrsync: manual pass panic: %v", r)
			}
			if !released {
				p.endPass()
			}
		}()
		if _, err := p.syncKind(runCtx, kind); err != nil {
			p.logf("arrsync: manual pass (%s): %v", kindOrAll(kind), err)
		}
		// A manual pass is an epoch too: the operator just refreshed a library
		// (or fixed its tags) and expects the jobs waiting on it to start.
		p.releaseHeld(runCtx)
		// Release the slot before the queue retry, exactly like the scheduled
		// pass: the operator's next refresh must not answer 409 while it runs.
		p.endPass()
		released = true
		// The same epoch is when unmatched queue rows get their match retried:
		// the title an earlier ingest could not find may be cached now.
		p.runAfterPass(runCtx)
	}()
	return nil
}

// Stop cancels the loop and waits for it to exit. Safe to call more than once
// and without Start.
func (p *Poller) Stop() {
	p.mu.Lock()
	p.stopped = true
	cancel := p.cancel
	p.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	p.Wait()
}

// Wait blocks until the loop goroutine (if any) has exited.
func (p *Poller) Wait() { p.wg.Wait() }

// secretKey names the encrypted secret one instance kind stores its key under
// (same layout as the arr settings API).
func secretKey(kind string) string { return "arr." + kind + ".api_key" }

// displayName is the default arr_instances.name for a kind.
func displayName(kind string) string {
	if kind == "" {
		return ""
	}
	return strings.ToUpper(kind[:1]) + kind[1:]
}

// kindOrAll labels a manual pass in logs.
func kindOrAll(kind string) string {
	if kind == "" {
		return "all"
	}
	return kind
}

// imdbIDLogLimit caps the junk id the drop warning quotes. An arr imdb id is
// "tt" plus digits, so anything longer is already garbage; 120 bytes is enough
// to recognise the value without pasting a whole path into a log line.
const imdbIDLogLimit = 120

// clipForLog returns at most limit bytes of s, cut on a rune boundary so the
// result stays valid UTF-8 for the %q that prints it. A cut value is not marked:
// the caller's message already says the value is junk.
func clipForLog(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
