package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/onllm-dev/onwatch/v2/internal/api"
	"github.com/onllm-dev/onwatch/v2/internal/store"
	"github.com/onllm-dev/onwatch/v2/internal/tracker"
)

// AnthropicAccountRouter attributes statusline samples to the Claude login
// that produced them, and records samples for logins other than the System
// default.
//
// Every Claude Code session runs the onWatch statusline hook, whichever login
// it uses (orca and CLAUDE_CONFIG_DIR give each login its own config dir), so
// one statusline file can hold any account's rate limits. The payload carries
// transcript_path, which lives under that session's config dir; the dir's
// .claude.json names the login. Attribution is by that identity, never by
// guesswork: a sample whose transcript or login cannot be read is dropped
// (errUnattributable). Only a payload with no transcript_path at all, which
// predates multi-account, goes to the System default as it always did. The
// daemon's own CLAUDE_CONFIG_DIR is never consulted: it says nothing about
// the session that wrote the sample. The sample's reset times then confirm the
// login, or name the one it really belongs to (see AttributeSample).
//
// Other logins are recorded read-only from their statusline samples: onWatch
// never refreshes or writes their credentials.
type AnthropicAccountRouter struct {
	store  *store.Store
	logger *slog.Logger

	defaultDir string // canonical ~/.claude
	homeDir    string

	mu            sync.Mutex
	identities    map[string]*claudeIdentityCache // config dir -> identity
	remembered    map[string]bool                 // non-default dirs saved to the store
	defaultSynced claudeIdentity                  // default identity last written to the store
	trackers      map[int64]*tracker.AnthropicTracker
	lastMtime     map[int64]time.Time
	reorder       time.Duration
	// changedAt is when each config dir was last signed in to another account
	// (its identity file's mtime). A sample written before that belongs to the
	// previous account and is dropped.
	changedAt map[string]time.Time
	// sessionDirs caches the config dir each statusline session id was found
	// in (see sessionDirLocked).
	sessionDirs map[string]string
	// followDefault lets a /login in ~/.claude move the System default to the
	// account signed in there. Off when the System default is an explicit
	// ANTHROPIC_TOKEN, whose account a local /login does not change.
	followDefault bool
}

// errUnattributable reports a sample whose Claude login cannot be determined.
// It is skipped, never stored under a guessed account.
var errUnattributable = errors.New("statusline sample cannot be attributed to a Claude login")

type claudeIdentityCache struct {
	mtime    time.Time
	size     int64
	identity claudeIdentity
}

// claudeIdentity is who is signed in to one config dir. It never holds a
// secret or an email address.
type claudeIdentity struct {
	ExternalID string // oauthAccount.accountUuid, or "dir:<hash>" without one
	Label      string
}

// claudeIdentityMaxBytes caps the .claude.json read. A larger file is treated
// as unreadable rather than parsed truncated.
const claudeIdentityMaxBytes = 8 << 20

// NewAnthropicAccountRouter returns a router for this machine's Claude logins.
func NewAnthropicAccountRouter(st *store.Store, logger *slog.Logger) *AnthropicAccountRouter {
	if logger == nil {
		logger = slog.Default()
	}
	home, _ := os.UserHomeDir()
	r := &AnthropicAccountRouter{
		store:       st,
		logger:      logger,
		homeDir:     home,
		identities:  map[string]*claudeIdentityCache{},
		remembered:  map[string]bool{},
		trackers:    map[int64]*tracker.AnthropicTracker{},
		lastMtime:   map[int64]time.Time{},
		reorder:     statuslineStalenessDefault,
		changedAt:   map[string]time.Time{},
		sessionDirs: map[string]string{},

		followDefault: true,
	}
	if home != "" {
		r.defaultDir = canonicalDir(filepath.Join(home, ".claude"))
	}
	return r
}

// canonicalDir resolves symlinks so two spellings of one dir compare equal.
func canonicalDir(dir string) string {
	dir = filepath.Clean(dir)
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return real
	}
	return dir
}

// claudeConfigDirFromTranscript returns the config dir a session transcript
// belongs to: transcripts live at <configDir>/projects/<project>/<id>.jsonl,
// so it is the parent of the nearest ancestor named "projects". It reports
// false when there is no such ancestor or the dir does not exist.
func claudeConfigDirFromTranscript(transcriptPath string) (string, bool) {
	if transcriptPath == "" {
		return "", false
	}
	p := filepath.Clean(transcriptPath)
	for {
		parent := filepath.Dir(p)
		if parent == p {
			return "", false
		}
		if filepath.Base(parent) == "projects" {
			dir := filepath.Dir(parent)
			if info, err := os.Stat(dir); err != nil || !info.IsDir() {
				return "", false
			}
			return canonicalDir(dir), true
		}
		p = parent
	}
}

// identityFile is where Claude Code keeps a config dir's login: ~/.claude.json
// for the default dir, <dir>/.claude.json for any other.
func (r *AnthropicAccountRouter) identityFile(dir string) string {
	if dir == r.defaultDir && r.homeDir != "" {
		return filepath.Join(r.homeDir, ".claude.json")
	}
	return filepath.Join(dir, ".claude.json")
}

// identity returns who is signed in to dir. The file is stat'ed on every call,
// so a /login switch is seen by the next sample, and parsed again only when
// its mtime or size changed. A file that exists but cannot be read or parsed
// (mid-write, oversized) keeps the last known identity; with none known it
// reports false.
func (r *AnthropicAccountRouter) identity(dir string) (claudeIdentity, bool) {
	cached := r.identities[dir]
	path := r.identityFile(dir)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		id := dirIdentity(dir)
		r.identities[dir] = &claudeIdentityCache{identity: id}
		return id, true
	}
	if err == nil && cached != nil && info.ModTime().Equal(cached.mtime) && info.Size() == cached.size {
		return cached.identity, true
	}
	var id claudeIdentity
	if err == nil {
		id, err = readClaudeIdentity(path, dir)
	}
	if err != nil {
		if cached != nil {
			return cached.identity, true
		}
		return claudeIdentity{}, false
	}
	switch {
	case cached != nil && cached.identity.ExternalID != id.ExternalID:
		// Another account (not just a new label, a plan change): samples
		// written before this file belong to whoever was signed in then.
		r.changedAt[dir] = info.ModTime()
	case cached == nil && (dir != r.defaultDir || r.defaultLoginChangedWhileStopped(id)):
		// First look since onWatch started. For another config dir a /login
		// while onWatch was stopped cannot be ruled out. ~/.claude.json is
		// rewritten by Claude Code all the time, so for ~/.claude its mtime
		// only counts when the login differs from the one recorded.
		r.changedAt[dir] = info.ModTime()
	}
	r.identities[dir] = &claudeIdentityCache{mtime: info.ModTime(), size: info.Size(), identity: id}
	return id, true
}

// defaultLoginChangedWhileStopped reports whether ~/.claude is signed in to an
// account other than the one the System default recorded.
func (r *AnthropicAccountRouter) defaultLoginChangedWhileStopped(id claudeIdentity) bool {
	if !id.isLogin() {
		return false
	}
	ext, err := r.store.AnthropicAccountExternalID(r.store.AnthropicDefaultAccountID())
	return err == nil && ext != "" && ext != id.ExternalID
}

// SetFollowDefaultLogin controls whether a /login in ~/.claude moves the
// System default (see SyncDefault). Call before use.
func (r *AnthropicAccountRouter) SetFollowDefaultLogin(follow bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.followDefault = follow
}

// readClaudeIdentity reads oauthAccount from a .claude.json. Without one the
// dir itself is the identity, so the account is still kept apart rather than
// merged into another. An unreadable, oversized or malformed file is an error,
// never a dir identity: that would invent an account.
func readClaudeIdentity(path, dir string) (claudeIdentity, error) {
	f, err := os.Open(path)
	if err != nil {
		return claudeIdentity{}, err
	}
	data, err := io.ReadAll(io.LimitReader(f, claudeIdentityMaxBytes+1))
	f.Close()
	if err != nil {
		return claudeIdentity{}, err
	}
	if len(data) > claudeIdentityMaxBytes {
		return claudeIdentity{}, fmt.Errorf("%s is larger than %d bytes", filepath.Base(path), claudeIdentityMaxBytes)
	}
	var doc struct {
		OAuthAccount *struct {
			AccountUUID               string `json:"accountUuid"`
			DisplayName               string `json:"displayName"`
			FullName                  string `json:"fullName"`
			OrganizationRateLimitTier string `json:"organizationRateLimitTier"`
			UserRateLimitTier         string `json:"userRateLimitTier"`
			SeatTier                  string `json:"seatTier"`
		} `json:"oauthAccount"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return claudeIdentity{}, err
	}
	if a := doc.OAuthAccount; a != nil && a.AccountUUID != "" {
		name := strings.TrimSpace(a.DisplayName)
		if name == "" {
			name = strings.TrimSpace(a.FullName)
		}
		if name == "" || strings.Contains(name, "@") {
			name = "Claude " + shortID(a.AccountUUID)
		}
		if plan := claudePlanName(a.OrganizationRateLimitTier, a.UserRateLimitTier, a.SeatTier); plan != "" {
			name += " (" + plan + ")"
		}
		return claudeIdentity{ExternalID: a.AccountUUID, Label: name}, nil
	}
	return dirIdentity(dir), nil
}

// dirIdentity names a config dir that has no oauthAccount.
func dirIdentity(dir string) claudeIdentity {
	sum := sha256.Sum256([]byte(dir))
	base := filepath.Base(dir)
	if base == "home" {
		base = filepath.Base(filepath.Dir(dir))
	}
	return claudeIdentity{
		ExternalID: "dir:" + hex.EncodeToString(sum[:])[:16],
		Label:      "Claude (" + shortID(base) + ")",
	}
}

func shortID(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

// claudePlanName turns a rate-limit tier such as default_claude_max_5x into a
// short plan name. Two logins of one person usually share a display name, so
// the plan is what tells them apart. Unknown tiers give no suffix.
func claudePlanName(tiers ...string) string {
	for _, tier := range tiers {
		t := strings.ToLower(tier)
		switch {
		case t == "":
			continue
		case strings.Contains(t, "max_20x"):
			return "Max 20x"
		case strings.Contains(t, "max_5x"):
			return "Max 5x"
		case strings.Contains(t, "max"):
			return "Max"
		case strings.Contains(t, "enterprise"):
			return "Enterprise"
		case strings.Contains(t, "team"):
			return "Team"
		case strings.Contains(t, "pro"), t == "default_claude_ai":
			return "Pro"
		}
	}
	return ""
}

// isLogin reports whether the identity is a real Claude login (an account
// uuid) rather than a config dir without one.
func (c claudeIdentity) isLogin() bool {
	return c.ExternalID != "" && !strings.HasPrefix(c.ExternalID, "dir:")
}

// Resolve returns the account a statusline sample belongs to and whether it
// is the System default account. It returns errUnattributable when the
// sample's login cannot be determined; the caller must skip that sample.
func (r *AnthropicAccountRouter) Resolve(transcriptPath string) (int64, bool, error) {
	return r.ResolveSample(statuslineOrigin{TranscriptPath: transcriptPath}, time.Time{})
}

// ResolveSample returns the account of a sample written at writtenAt (the
// statusline file's mtime) by the session origin describes. The config dir is
// found, in order, by:
//
//   - the session id, listed in <dir>/sessions while the session runs. It is
//     right even when a profile shares ~/.claude/projects through a symlink
//     (orca does), so its transcript paths point into ~/.claude;
//   - the transcript path, unless it points into ~/.claude while a known
//     login shares that projects dir: then either login could have written
//     it, and the sample is unattributable;
//   - neither: the System default, but only while it is the only login known.
//
// A sample written before its config dir was signed in to another account is
// the previous account's and is unattributable too. A zero writtenAt skips
// that check.
func (r *AnthropicAccountRouter) ResolveSample(origin statuslineOrigin, writtenAt time.Time) (int64, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.defaultDir == "" {
		return r.store.AnthropicDefaultAccountID(), true, nil // no home dir: there is only one login
	}

	def, defKnown, err := r.syncDefaultLocked()
	if err != nil {
		return 0, false, errUnattributable
	}
	defaultID := r.store.AnthropicDefaultAccountID()
	known := r.knownDirsLocked()
	dir, bySession := r.sessionDirLocked(origin.SessionID, known)
	switch {
	case bySession:
	case origin.TranscriptPath != "":
		var ok bool
		if dir, ok = claudeConfigDirFromTranscript(origin.TranscriptPath); !ok {
			// A removed profile dir or a path outside any config dir.
			return 0, false, errUnattributable
		}
		if dir == r.defaultDir && r.sharesDefaultProjectsLocked(known) {
			return 0, false, errUnattributable
		}
	case len(known) > 0:
		// No transcript path and no known session: any login could have
		// written it.
		return 0, false, errUnattributable
	default:
		dir = r.defaultDir
	}
	if dir != r.defaultDir {
		// Read the dir's login now, so a /login there is noticed before
		// this sample is judged against it.
		r.identity(dir)
	}
	if !writtenAt.IsZero() && writtenAt.Before(r.changedAt[dir]) {
		return 0, false, errUnattributable
	}
	return r.resolveDirLocked(dir, def, defKnown, defaultID)
}

// knownDirsLocked lists the config dirs other than ~/.claude that onWatch
// knows (remembered from earlier samples or configured), canonical and
// existing.
func (r *AnthropicAccountRouter) knownDirsLocked() []string {
	stored, err := r.store.AnthropicConfigDirs()
	if err != nil {
		r.logger.Warn("Failed to read remembered Claude config dirs", "error", err)
	}
	seen := map[string]bool{}
	var dirs []string
	add := func(dir string) {
		if dir == "" {
			return
		}
		dir = canonicalDir(dir)
		if dir == r.defaultDir || seen[dir] {
			return
		}
		seen[dir] = true
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			dirs = append(dirs, dir)
		}
	}
	for _, d := range stored {
		add(d)
	}
	for d := range r.remembered {
		add(d)
	}
	sort.Strings(dirs)
	return dirs
}

// sessionFileMaxBytes caps a <dir>/sessions/<pid>.json read.
const sessionFileMaxBytes = 64 << 10

// sessionDirLocked finds the config dir whose sessions dir lists sessionID,
// among ~/.claude and the known dirs. Only regular *.json session records are
// read, through a bounded reader: never a symlink, and never the *.key files
// beside them, which hold a peer token. A found session is cached.
func (r *AnthropicAccountRouter) sessionDirLocked(sessionID string, known []string) (string, bool) {
	if sessionID == "" {
		return "", false
	}
	if dir, ok := r.sessionDirs[sessionID]; ok {
		if _, err := os.Stat(dir); err == nil {
			return dir, true
		}
		delete(r.sessionDirs, sessionID)
	}
	for _, dir := range append([]string{r.defaultDir}, known...) {
		matches, _ := filepath.Glob(filepath.Join(dir, "sessions", "*.json"))
		for _, path := range matches {
			if readSessionID(path) == sessionID {
				if len(r.sessionDirs) >= maxCachedSessions {
					r.sessionDirs = map[string]string{}
				}
				r.sessionDirs[sessionID] = dir
				return dir, true
			}
		}
	}
	return "", false
}

// maxCachedSessions bounds the session id -> config dir cache.
const maxCachedSessions = 256

// readSessionID returns the sessionId of one session record, "" when the file
// is not a regular file, is larger than sessionFileMaxBytes, or does not parse.
func readSessionID(path string) string {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, sessionFileMaxBytes+1))
	if err != nil || len(data) > sessionFileMaxBytes {
		return ""
	}
	var rec struct {
		SessionID string `json:"sessionId"`
	}
	if json.Unmarshal(data, &rec) != nil {
		return ""
	}
	return rec.SessionID
}

// sharesDefaultProjectsLocked reports whether a known config dir's projects
// dir is ~/.claude/projects (a symlink, as orca sets up), so a transcript
// path under ~/.claude does not tell the logins apart.
func (r *AnthropicAccountRouter) sharesDefaultProjectsLocked(known []string) bool {
	defaultProjects := canonicalDir(filepath.Join(r.defaultDir, "projects"))
	for _, dir := range known {
		if canonicalDir(filepath.Join(dir, "projects")) == defaultProjects {
			return true
		}
	}
	return false
}

// SyncDefault records who is signed in to ~/.claude now. After a /login to
// another account that account becomes the System default (see
// store.EnsureAnthropicAccount), so the default agent's next sample is stored
// under it rather than merged into the previous account's history.
//
// It returns an error when the switch could not be recorded: until it is,
// the System default still names the previous account, so nothing from
// ~/.claude may be stored.
func (r *AnthropicAccountRouter) SyncDefault() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.defaultDir == "" {
		return nil
	}
	_, _, err := r.syncDefaultLocked()
	return err
}

// syncDefaultLocked reads the ~/.claude identity and records it as the System
// default login when it changed. A non-nil error means a changed login could
// not be recorded.
func (r *AnthropicAccountRouter) syncDefaultLocked() (claudeIdentity, bool, error) {
	def, defKnown := r.identity(r.defaultDir)
	if !defKnown || def == r.defaultSynced || !def.isLogin() {
		return def, defKnown, nil
	}
	if !r.followDefault {
		// The System default is an explicit token's account. It takes the
		// identity first seen in ~/.claude (and its label), but a later
		// /login there never moves it.
		if ext, err := r.store.AnthropicAccountExternalID(r.store.AnthropicDefaultAccountID()); err == nil && (ext == "" || ext == def.ExternalID) {
			if _, err := r.store.EnsureAnthropicAccount(def.ExternalID, def.Label, true); err != nil {
				r.logger.Warn("Failed to record the default Claude login", "error", err)
				return def, defKnown, err
			}
		}
		r.defaultSynced = def
		return def, defKnown, nil
	}
	before := r.store.AnthropicDefaultAccountID()
	id, err := r.store.EnsureAnthropicAccount(def.ExternalID, def.Label, true)
	if err != nil {
		// Retried on the next sample; until then nothing is attributed.
		r.logger.Warn("Failed to record the default Claude login", "error", err)
		return def, defKnown, err
	}
	r.defaultSynced = def
	if id != before {
		// Neither account's router tracker may carry state across the switch:
		// one of them is now the default agent's, the other starts afresh.
		delete(r.trackers, id)
		delete(r.trackers, before)
		delete(r.lastMtime, id)
		delete(r.lastMtime, before)
		r.logger.Info("Claude login in ~/.claude changed; tracking it as its own account", "account", id, "previous", before)
	}
	return def, defKnown, nil
}

// ResolveDir returns the account signed in to a config dir right now, as
// Resolve would for a sample from a session in that dir.
func (r *AnthropicAccountRouter) ResolveDir(dir string) (int64, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.defaultDir == "" {
		return r.store.AnthropicDefaultAccountID(), true, nil
	}
	// No sync here: this runs on the login poller's goroutine, and the
	// default only switches on the default agent's (see SyncDefault).
	def, defKnown := r.identity(r.defaultDir)
	return r.resolveDirLocked(canonicalDir(dir), def, defKnown, r.store.AnthropicDefaultAccountID())
}

func (r *AnthropicAccountRouter) resolveDirLocked(dir string, def claudeIdentity, defKnown bool, defaultID int64) (int64, bool, error) {
	if dir == r.defaultDir && (r.followDefault || !def.isLogin()) {
		return defaultID, true, nil
	}
	id, ok := r.identity(dir)
	if !ok {
		return 0, false, errUnattributable
	}
	// The System default's account is the one its row records, not the one
	// signed in to ~/.claude right now: until a /login there is recorded
	// (by the default agent), the default is still the previous account.
	defExt, err := r.store.AnthropicAccountExternalID(defaultID)
	if err != nil {
		return 0, false, err
	}
	if defExt == "" && r.followDefault && defKnown && def.isLogin() {
		// Nothing recorded yet (a new database): the default takes the
		// login signed in to ~/.claude on its first poll.
		defExt = def.ExternalID
	}
	if id.isLogin() && id.ExternalID == defExt {
		// A config dir signed in to the System default's login.
		return defaultID, true, nil
	}
	accountID, err := r.store.EnsureAnthropicAccount(id.ExternalID, id.Label, false)
	if err != nil {
		return 0, false, err
	}
	if !r.remembered[dir] {
		if err := r.store.RememberAnthropicConfigDir(dir); err != nil {
			r.logger.Warn("Failed to remember a Claude config dir", "error", err)
		} else {
			r.remembered[dir] = true
		}
	}
	return accountID, accountID == defaultID, nil
}

// DirLabel is the display label of the login signed in to dir ("" when its
// identity cannot be read). It is a name and plan, never an email or path.
func (r *AnthropicAccountRouter) DirLabel(dir string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	id, ok := r.identity(canonicalDir(dir))
	if !ok {
		return ""
	}
	return id.Label
}

// ConfigDirs lists the config dirs other than ~/.claude that hold a Claude
// login onWatch has seen, and that still exist.
func (r *AnthropicAccountRouter) ConfigDirs() []string {
	stored, err := r.store.AnthropicConfigDirs()
	if err != nil {
		r.logger.Warn("Failed to read remembered Claude config dirs", "error", err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	seen := map[string]bool{}
	var dirs []string
	add := func(dir string) {
		if dir == "" || dir == r.defaultDir || seen[dir] {
			return
		}
		seen[dir] = true
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			dirs = append(dirs, dir)
		}
	}
	for _, d := range stored {
		add(d)
	}
	for d := range r.remembered {
		add(d)
	}
	return dirs
}

// Record stores a statusline sample for a non-default account and feeds its
// tracker. The same file mtime is stored once per account, and an idle
// session's older reading (olderThanStored) not at all. It reports whether a
// new row was written.
func (r *AnthropicAccountRouter) Record(snapshot *api.AnthropicSnapshot, rawMtime time.Time) (bool, error) {
	if snapshot.AccountID <= 0 {
		return false, fmt.Errorf("anthropic account router: snapshot without an account")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if last, ok := r.lastMtime[snapshot.AccountID]; ok && !rawMtime.IsZero() && rawMtime.Equal(last) {
		return false, nil
	}
	// Checked under the lock, so an API reading stored meanwhile (RecordAPI)
	// is seen.
	if olderThanStored(r.store, snapshot.AccountID, snapshot) {
		r.logger.Debug("Skipping statusline sample older than the account's stored usage", "account", snapshot.AccountID)
		return false, nil
	}
	if err := r.storeLocked(snapshot); err != nil {
		return false, err
	}
	r.lastMtime[snapshot.AccountID] = rawMtime
	return true, nil
}

// RecordAPI stores a usage-API snapshot for a non-default account and feeds
// the same tracker its statusline samples use, so one account never has two
// trackers opening and closing its cycles.
func (r *AnthropicAccountRouter) RecordAPI(snapshot *api.AnthropicSnapshot) error {
	if snapshot.AccountID <= 0 {
		return fmt.Errorf("anthropic account router: snapshot without an account")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.storeLocked(snapshot)
}

func (r *AnthropicAccountRouter) storeLocked(snapshot *api.AnthropicSnapshot) error {
	if _, err := r.store.InsertAnthropicSnapshot(snapshot); err != nil {
		return err
	}
	tr := r.trackers[snapshot.AccountID]
	if tr == nil {
		tr = tracker.NewAnthropicTrackerForAccount(r.store, r.logger, snapshot.AccountID)
		tr.SetReorderWindow(r.reorder)
		r.trackers[snapshot.AccountID] = tr
	}
	if err := tr.Process(snapshot); err != nil {
		r.logger.Error("Anthropic tracker processing failed", "account", snapshot.AccountID, "error", err)
	}
	return nil
}

// SetReorderWindow matches the trackers' reorder window to the agent's
// statusline staleness window.
func (r *AnthropicAccountRouter) SetReorderWindow(d time.Duration) {
	if d <= 0 {
		return
	}
	r.mu.Lock()
	r.reorder = d
	for _, tr := range r.trackers {
		tr.SetReorderWindow(d)
	}
	r.mu.Unlock()
}
