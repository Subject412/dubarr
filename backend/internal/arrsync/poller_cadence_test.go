package arrsync

// The per-kind cadence matrix (0.9 Decision 5): one loop, one pass slot, and
// each product read only once its own interval has elapsed. The clock and the
// ticker are hand driven, so no real cadence is ever waited out.

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/arr"
	"github.com/Subject412/dubarr/backend/internal/settings"
)

// countingRadarr counts one listing per pass so a test can tell which kinds a
// wake actually visited.
type countingRadarr struct {
	fakeRadarr
	lists atomic.Int64
}

func (c *countingRadarr) Movies(ctx context.Context) ([]arr.Movie, error) {
	c.lists.Add(1)
	return c.fakeRadarr.Movies(ctx)
}

// countingSonarr is the Sonarr half, with an optional gate so a manual pass can
// hold the shared slot while a scheduled wake is due.
type countingSonarr struct {
	fakeSonarrLang
	lists atomic.Int64
	mu    sync.Mutex
	gate  chan struct{}
}

func (c *countingSonarr) Series(ctx context.Context) ([]arr.Series, error) {
	c.lists.Add(1)
	c.mu.Lock()
	gate := c.gate
	c.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return c.fakeSonarrLang.Series(ctx)
}

// block makes the next Series call wait until the channel closes (nil clears).
func (c *countingSonarr) block(ch chan struct{}) {
	c.mu.Lock()
	c.gate = ch
	c.mu.Unlock()
}

// cadenceRig is one appliance data dir with both kinds enabled, hand-driven
// sources, a fake clock and a fake ticker.
type cadenceRig struct {
	t      *testing.T
	rig    *rig
	radarr *countingRadarr
	sonarr *countingSonarr
	clock  *fakeClock
	logs   *logCapture
	poller *Poller
	ticker *fakeTicker
}

func newCadenceRig(t *testing.T) *cadenceRig {
	t.Helper()
	r := newRig(t)
	r.configure(
		settings.ArrConnection{Kind: "radarr", BaseURL: "http://radarr.invalid", Enabled: true},
		settings.ArrConnection{Kind: "sonarr", BaseURL: "http://sonarr.invalid", Enabled: true},
	)
	r.key("radarr", "key-radarr")
	r.key("sonarr", "key-sonarr")
	return &cadenceRig{
		t:   t,
		rig: r,
		radarr: &countingRadarr{fakeRadarr: fakeRadarr{movies: []arr.Movie{{
			ID: 7, Title: "Shrek", Year: 2001, HasFile: true,
			Path:             "/media/movies/Shrek",
			OriginalLanguage: arr.Language{ID: 1, Name: "English"},
			MovieFile:        &arr.MediaFile{Path: "/media/movies/Shrek/Shrek.mkv"},
		}}}},
		sonarr: &countingSonarr{fakeSonarrLang: fakeSonarrLang{
			series: []arr.Series{{ID: 3, Title: "The Expanse", Year: 2015,
				OriginalLanguage: arr.Language{ID: 2, Name: "English"}}},
			episodes: map[int][]arr.Episode{3: {{
				ID: 42, SeriesID: 3, SeasonNumber: 1, EpisodeNumber: 1, Title: "Dulcinea",
			}}},
		}},
		clock: newFakeClock(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)),
		logs:  &logCapture{},
	}
}

// start (re)builds the poller over the same store and sources. Calling it
// after Stop models a restart: Start seeds lastPass, so boot is a full pass.
func (c *cadenceRig) start(boot time.Duration) {
	c.t.Helper()
	p, err := New(Deps{
		Store:     c.rig.store,
		Settings:  c.rig.settings,
		Secrets:   c.rig.secrets,
		Interval:  boot,
		Timeout:   testHTTPTimeout,
		Logf:      c.logs.logf,
		NewRadarr: func(string, string) (RadarrSource, error) { return c.radarr, nil },
		NewSonarr: func(string, string) (SonarrSource, error) { return c.sonarr, nil },
	})
	if err != nil {
		c.t.Fatalf("New: %v", err)
	}
	c.poller = p
	c.ticker = newFakeTicker()
	p.now = c.clock.Now
	p.newTicker = func(time.Duration) pollTicker { return c.ticker }
	p.Start(context.Background())
	c.t.Cleanup(p.Stop)
}

// setOptions stores both per-product sections through the validated API.
func (c *cadenceRig) setOptions(radarrSec, sonarrSec int) {
	c.t.Helper()
	radarr, err := json.Marshal(settings.ArrRadarrOptions{
		PollIntervalSec:       radarrSec,
		HideUnmonitoredMovies: true,
	})
	if err != nil {
		c.t.Fatalf("marshal radarr options: %v", err)
	}
	sonarr, err := json.Marshal(settings.ArrSonarrOptions{
		PollIntervalSec:         sonarrSec,
		HideUnmonitoredEpisodes: true,
	})
	if err != nil {
		c.t.Fatalf("marshal sonarr options: %v", err)
	}
	if err := c.rig.settings.Set(context.Background(), settings.KeyArrRadarrOptions, radarr); err != nil {
		c.t.Fatalf("set radarr options: %v", err)
	}
	if err := c.rig.settings.Set(context.Background(), settings.KeyArrSonarrOptions, sonarr); err != nil {
		c.t.Fatalf("set sonarr options: %v", err)
	}
}

// rawRadarr writes the Radarr section straight into the settings table, past
// Set's validation, so a hand-edited row can be exercised.
func (c *cadenceRig) rawRadarr(body string) {
	c.t.Helper()
	if _, err := c.rig.store.DB.Exec(
		`INSERT INTO settings (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		settings.KeyArrRadarrOptions, body); err != nil {
		c.t.Fatalf("store raw radarr options: %v", err)
	}
}

// wake advances the clock and delivers one tick.
func (c *cadenceRig) wake(d time.Duration) {
	c.t.Helper()
	c.clock.Advance(d)
	c.ticker.ch <- c.clock.Now()
}

// waitFor blocks until a counter reaches want.
func (c *cadenceRig) waitFor(t *testing.T, what string, counter *atomic.Int64, want int64) {
	t.Helper()
	deadline := time.Now().Add(testPassTimeout)
	for time.Now().Before(deadline) {
		if counter.Load() >= want {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("%s listings = %d, want at least %d", what, counter.Load(), want)
}

// waitIdle blocks until the single pass slot is released, so a test can assert
// exactly what one wake did before moving the clock again.
func (c *cadenceRig) waitIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(testPassTimeout)
	for c.poller.Syncing() {
		if time.Now().After(deadline) {
			t.Fatal("the poller stayed busy")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// lastPassTime reads the scheduled stamp for one kind under the poller's lock.
func (c *cadenceRig) lastPassTime(kind string) time.Time {
	c.poller.mu.Lock()
	defer c.poller.mu.Unlock()
	return c.poller.lastPass[kind]
}

// TestRadarrPollsAtItsOwnCadenceWhileSonarrWaits pins the owner's revision:
// Radarr 60 / Sonarr 900 means Radarr is not read because Sonarr chose 900,
// and the slow kind is never read by the fast kind's wake.
func TestRadarrPollsAtItsOwnCadenceWhileSonarrWaits(t *testing.T) {
	c := newCadenceRig(t)
	c.setOptions(60, 900)
	c.start(time.Minute)
	c.waitFor(t, "radarr", &c.radarr.lists, 1)
	c.waitFor(t, "sonarr", &c.sonarr.lists, 1)
	c.waitIdle(t)

	c.wake(60 * time.Second)
	c.waitFor(t, "radarr", &c.radarr.lists, 2)
	c.waitIdle(t)
	if got := c.sonarr.lists.Load(); got != 1 {
		t.Fatalf("sonarr listings after a Radarr-only wake = %d, want 1 (the slow kind was read)", got)
	}

	c.wake(60 * time.Second) // t+120
	c.waitFor(t, "radarr", &c.radarr.lists, 3)
	c.waitIdle(t)
	c.wake(60 * time.Second) // t+180
	c.waitFor(t, "radarr", &c.radarr.lists, 4)
	c.waitIdle(t)
	if got := c.sonarr.lists.Load(); got != 1 {
		t.Fatalf("sonarr listings after three Radarr wakes = %d, want 1", got)
	}

	c.wake(720 * time.Second) // t+900
	c.waitFor(t, "sonarr", &c.sonarr.lists, 2)
	c.waitIdle(t)
	if got := c.radarr.lists.Load(); got != 5 {
		t.Errorf("radarr listings at t+900 = %d, want 5 (its own cadence kept running)", got)
	}
}

// TestSkippedKindKeepsItsRowsAndLastSeen pins the safety rule: a skipped kind
// is untouched, not "un-synced" — its row, its last_seen_at and the row count
// survive Radarr-only wakes.
func TestSkippedKindKeepsItsRowsAndLastSeen(t *testing.T) {
	c := newCadenceRig(t)
	c.setOptions(60, 900)
	c.start(time.Minute)
	c.waitFor(t, "radarr", &c.radarr.lists, 1)
	c.waitFor(t, "sonarr", &c.sonarr.lists, 1)
	c.waitIdle(t)

	sentinel := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := c.rig.store.DB.Exec(
		`UPDATE arr_library_cache
		    SET last_seen_at = ?, updated_at = ?
		  WHERE media_type = 'episode'`, sentinel, sentinel); err != nil {
		t.Fatalf("stamp sentinel: %v", err)
	}

	for i := int64(2); i <= 4; i++ {
		c.wake(60 * time.Second)
		c.waitFor(t, "radarr", &c.radarr.lists, i)
		c.waitIdle(t)
	}

	var lastSeen, updated time.Time
	var rows int
	if err := c.rig.store.DB.QueryRow(
		`SELECT last_seen_at, updated_at, COUNT(*) FROM arr_library_cache WHERE media_type = 'episode'`,
	).Scan(&lastSeen, &updated, &rows); err != nil {
		t.Fatalf("read sonarr row: %v", err)
	}
	if rows != 1 {
		t.Errorf("sonarr episode rows = %d, want 1 (a skipped kind is not deleted)", rows)
	}
	if !lastSeen.Equal(sentinel) {
		t.Errorf("sonarr last_seen_at = %v, want %v (a skipped kind is not observed)", lastSeen, sentinel)
	}
	if !updated.Equal(sentinel) {
		t.Errorf("sonarr updated_at = %v, want %v", updated, sentinel)
	}
}

// TestManualRefreshIgnoresCadence pins that a manual pass names its kind (or
// both), ignores cadence, shares the one slot and moves no lastPass.
func TestManualRefreshIgnoresCadence(t *testing.T) {
	c := newCadenceRig(t)
	c.setOptions(60, 900)
	c.start(time.Minute)
	c.waitFor(t, "radarr", &c.radarr.lists, 1)
	c.waitFor(t, "sonarr", &c.sonarr.lists, 1)
	c.waitIdle(t)

	radarrBefore := c.lastPassTime(string(arr.KindRadarr))
	sonarrBefore := c.lastPassTime(string(arr.KindSonarr))

	gate := make(chan struct{})
	c.sonarr.block(gate)
	if err := c.poller.Trigger(context.Background(), string(arr.KindSonarr)); err != nil {
		t.Fatalf("Trigger(sonarr): %v", err)
	}
	// Wait until the manual Sonarr pass holds the slot.
	c.waitFor(t, "sonarr", &c.sonarr.lists, 2)
	if err := c.poller.Trigger(context.Background(), string(arr.KindRadarr)); !errors.Is(err, ErrSyncBusy) {
		t.Fatalf("Trigger during a pass = %v, want ErrSyncBusy", err)
	}
	close(gate)
	c.sonarr.block(nil)
	c.waitIdle(t)
	if got := c.radarr.lists.Load(); got != 1 {
		t.Errorf("radarr listings after a refused trigger = %d, want 1", got)
	}

	// An unkinded Trigger passes both, regardless of cadence.
	if err := c.poller.Trigger(context.Background(), ""); err != nil {
		t.Fatalf("Trigger(all): %v", err)
	}
	c.waitFor(t, "radarr", &c.radarr.lists, 2)
	c.waitFor(t, "sonarr", &c.sonarr.lists, 3)
	c.waitIdle(t)

	if got := c.lastPassTime(string(arr.KindRadarr)); !got.Equal(radarrBefore) {
		t.Errorf("manual pass moved Radarr lastPass from %v to %v", radarrBefore, got)
	}
	if got := c.lastPassTime(string(arr.KindSonarr)); !got.Equal(sonarrBefore) {
		t.Errorf("manual pass moved Sonarr lastPass from %v to %v", sonarrBefore, got)
	}
}

// TestInvalidSectionKeepsThatKindsCadence pins the guard: a malformed or
// non-positive Radarr section keeps Radarr's previous cadence, logs once naming
// the section, never spins, and leaves Sonarr on its own interval.
func TestInvalidSectionKeepsThatKindsCadence(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"non-positive", `{"poll_interval_sec":0}`},
		{"malformed", `{not json`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := newCadenceRig(t)
			c.setOptions(60, 900)
			c.start(time.Minute)
			c.waitFor(t, "radarr", &c.radarr.lists, 1)
			c.waitFor(t, "sonarr", &c.sonarr.lists, 1)
			c.waitIdle(t)

			c.rawRadarr(tc.body)

			c.wake(60 * time.Second)
			c.waitFor(t, "radarr", &c.radarr.lists, 2)
			c.waitIdle(t)
			if n := c.logs.count(settings.KeyArrRadarrOptions); n != 1 {
				t.Fatalf("invalid Radarr section logged %d times, want once", n)
			}
			if got := c.sonarr.lists.Load(); got != 1 {
				t.Fatalf("sonarr listings after a bad Radarr section = %d, want 1", got)
			}

			// The cadence kept running: the next due wake still reads Radarr.
			c.wake(60 * time.Second)
			c.waitFor(t, "radarr", &c.radarr.lists, 3)
			c.waitIdle(t)
			if n := c.logs.count(settings.KeyArrRadarrOptions); n != 1 {
				t.Errorf("invalid Radarr section logged %d times, want still once (no spin)", n)
			}

			// Sonarr is unaffected and runs at its own 900 s.
			c.wake(780 * time.Second) // t+900
			c.waitFor(t, "sonarr", &c.sonarr.lists, 2)
			c.waitIdle(t)
			if got := c.poller.Interval(); got != 60*time.Second {
				t.Errorf("wake cadence = %v, want the kept 60s", got)
			}
		})
	}
}

// TestFirstWakeRunsBothKinds pins that Start seeds lastPass to the zero time,
// so boot is a full pass and a restart behaves the same way.
func TestFirstWakeRunsBothKinds(t *testing.T) {
	c := newCadenceRig(t)
	c.setOptions(60, 900)
	c.start(time.Minute)
	c.waitFor(t, "radarr", &c.radarr.lists, 1)
	c.waitFor(t, "sonarr", &c.sonarr.lists, 1)
	c.waitIdle(t)

	c.poller.Stop()
	c.start(time.Minute)
	c.waitFor(t, "radarr", &c.radarr.lists, 2)
	c.waitFor(t, "sonarr", &c.sonarr.lists, 2)
	c.waitIdle(t)
}

// TestEqualIntervalsCollapseToOnePass pins that equal intervals wake once and
// visit each kind once, never twice.
func TestEqualIntervalsCollapseToOnePass(t *testing.T) {
	c := newCadenceRig(t)
	c.setOptions(60, 60)
	c.start(time.Minute)
	c.waitFor(t, "radarr", &c.radarr.lists, 1)
	c.waitFor(t, "sonarr", &c.sonarr.lists, 1)
	c.waitIdle(t)

	c.wake(60 * time.Second)
	c.waitFor(t, "radarr", &c.radarr.lists, 2)
	c.waitFor(t, "sonarr", &c.sonarr.lists, 2)
	c.waitIdle(t)

	// A wake with no elapsed cadence runs nothing; the next due wake runs once.
	c.wake(0)
	c.wake(60 * time.Second)
	c.waitFor(t, "radarr", &c.radarr.lists, 3)
	c.waitFor(t, "sonarr", &c.sonarr.lists, 3)
	c.waitIdle(t)
	if got := c.radarr.lists.Load(); got != 3 {
		t.Errorf("radarr listings = %d, want 3 (one pass per wake)", got)
	}
	if got := c.sonarr.lists.Load(); got != 3 {
		t.Errorf("sonarr listings = %d, want 3 (one pass per wake)", got)
	}
}

// TestLegacySeedReachesBothKinds pins upgrade behaviour: a pre-0.9 arr.options
// interval is served through the Phase 1 read-time seed, so both products keep
// the chosen cadence without a row of their own.
func TestLegacySeedReachesBothKinds(t *testing.T) {
	c := newCadenceRig(t)
	if _, err := c.rig.store.DB.Exec(
		`DELETE FROM settings WHERE key IN (?, ?)`,
		settings.KeyArrRadarrOptions, settings.KeyArrSonarrOptions,
	); err != nil {
		t.Fatalf("delete per-product options: %v", err)
	}
	if _, err := c.rig.store.DB.Exec(
		`INSERT INTO settings (key, value) VALUES (?, ?)`,
		"arr.options", `{"poll_interval_sec":60}`,
	); err != nil {
		t.Fatalf("seed legacy arr.options: %v", err)
	}

	c.start(time.Minute)
	c.waitFor(t, "radarr", &c.radarr.lists, 1)
	c.waitFor(t, "sonarr", &c.sonarr.lists, 1)
	c.waitIdle(t)
	if got := c.poller.Interval(); got != 60*time.Second {
		t.Fatalf("wake cadence = %v, want the seeded 60s", got)
	}

	// Both kinds are due at the seeded 60 s, so the seed reached both.
	c.wake(60 * time.Second)
	c.waitFor(t, "radarr", &c.radarr.lists, 2)
	c.waitFor(t, "sonarr", &c.sonarr.lists, 2)
	c.waitIdle(t)
}
