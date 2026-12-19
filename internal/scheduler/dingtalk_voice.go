package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
)

const (
	kvDingTalkVoiceSamples  = "dingtalk_voice_samples_v1"
	kvDingTalkVoiceProfile  = "dingtalk_voice_profile_v1"
	kvDingTalkVoiceExcluded = "dingtalk_voice_excluded_v1"
	maxVoiceSamplesStored   = 180
	maxVoiceExcludedStored  = 2000
)

// InvalidateDingTalkVoiceCache resets the in-memory voice cache flag so subsequent reads
// reload freshly synced samples, profile, and exclusion ledger from SQLite.
func (s *Scheduler) InvalidateDingTalkVoiceCache() {
	if s == nil {
		return
	}
	s.dtVoiceMu.Lock()
	s.dtVoiceLoaded = false
	s.dtVoiceMu.Unlock()
}

func (s *Scheduler) activeVoiceSamplesLocked() []domain.DingTalkVoiceSample {
	if len(s.dtVoiceSamples) == 0 {
		return nil
	}
	out := make([]domain.DingTalkVoiceSample, 0, len(s.dtVoiceSamples))
	for _, it := range s.dtVoiceSamples {
		if it.DeletedAt != nil {
			continue
		}
		out = append(out, it)
	}
	return out
}

// ensureVoiceCacheLocked loads samples, profile, and exclusion ledger from SQLite once into memory.
// Returns an error on transient DB failure without overwriting or corrupting existing persisted state.
func (s *Scheduler) ensureVoiceCacheLocked(ctx context.Context) error {
	if s.dtVoiceLoaded {
		return nil
	}
	if s.store == nil {
		return errors.New("store not initialized")
	}
	loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	rawSamples, err := s.store.GetKV(loadCtx, kvDingTalkVoiceSamples)
	if err != nil {
		return err
	}
	rawProfile, err := s.store.GetKV(loadCtx, kvDingTalkVoiceProfile)
	if err != nil {
		return err
	}
	rawExcluded, err := s.store.GetKV(loadCtx, kvDingTalkVoiceExcluded)
	if err != nil {
		return err
	}

	var samples []domain.DingTalkVoiceSample
	if strings.TrimSpace(rawSamples) != "" {
		if uErr := json.Unmarshal([]byte(rawSamples), &samples); uErr != nil {
			return uErr
		}
	}
	var prof domain.DingTalkVoiceProfile
	if strings.TrimSpace(rawProfile) != "" {
		if uErr := json.Unmarshal([]byte(rawProfile), &prof); uErr != nil {
			return uErr
		}
	}
	var excl []string
	if strings.TrimSpace(rawExcluded) != "" {
		if uErr := json.Unmarshal([]byte(rawExcluded), &excl); uErr != nil {
			return uErr
		}
	}

	exclSet := make(map[string]bool, len(excl))
	for _, k := range excl {
		if k != "" {
			exclSet[k] = true
		}
	}
	s.dtVoiceSamples = samples
	s.dtVoiceProfile = prof
	s.dtVoiceExcluded = excl
	s.dtVoiceExcludedSet = exclSet
	s.dtVoiceLoaded = true
	return nil
}

func (s *Scheduler) persistVoiceSamplesLocked(ctx context.Context, samples []domain.DingTalkVoiceSample) error {
	if len(samples) > maxVoiceSamplesStored {
		samples = samples[len(samples)-maxVoiceSamplesStored:]
	}
	raw, err := json.Marshal(samples)
	if err != nil {
		return err
	}
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.store.SetKV(dbCtx, kvDingTalkVoiceSamples, string(raw)); err != nil {
		return err
	}
	s.dtVoiceSamples = samples
	return nil
}

func (s *Scheduler) persistVoiceProfileLocked(ctx context.Context, prof domain.DingTalkVoiceProfile) error {
	prof.Learning = false
	raw, err := json.Marshal(prof)
	if err != nil {
		return err
	}
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.store.SetKV(dbCtx, kvDingTalkVoiceProfile, string(raw)); err != nil {
		return err
	}
	s.dtVoiceProfile = prof
	return nil
}

func (s *Scheduler) persistVoiceExcludedLocked(ctx context.Context, keys []string) error {
	if len(keys) > maxVoiceExcludedStored {
		keys = keys[len(keys)-maxVoiceExcludedStored:]
	}
	raw, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.store.SetKV(dbCtx, kvDingTalkVoiceExcluded, string(raw)); err != nil {
		return err
	}
	s.dtVoiceExcluded = keys
	set := make(map[string]bool, len(keys))
	for _, k := range keys {
		if k != "" {
			set[k] = true
		}
	}
	s.dtVoiceExcludedSet = set
	return nil
}

// startDingTalkVoiceWorker starts a single bounded async worker tied to RunBackgroundLoops ctx
// so burst self-messages coalesce into batched SQLite writes without spawning unbounded goroutines.
func (s *Scheduler) startDingTalkVoiceWorker(ctx context.Context) {
	s.dtVoiceMu.Lock()
	if s.dtVoiceSampleCh != nil {
		s.dtVoiceMu.Unlock()
		return
	}
	ch := make(chan domain.DingTalkVoiceSample, 64)
	s.dtVoiceSampleCh = ch
	s.dtVoiceMu.Unlock()

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case first := <-ch:
				batch := []domain.DingTalkVoiceSample{first}
				// Coalesce any immediately queued burst items
				for len(batch) < 32 {
					select {
					case more := <-ch:
						batch = append(batch, more)
					default:
						goto flush
					}
				}
			flush:
				if s.quitting.Load() {
					return
				}
				s.recordDingTalkVoiceSamples(ctx, batch)
			}
		}
	}()
}

// EnqueueDingTalkVoiceSample submits a pre-cleaned self-authored DingTalk message to the bounded async
// worker (dropping cleanly if full or shutting down, never blocking live stream handling).
func (s *Scheduler) EnqueueDingTalkVoiceSample(sample domain.DingTalkVoiceSample) {
	if s.quitting.Load() {
		return
	}
	s.dtVoiceMu.Lock()
	ch := s.dtVoiceSampleCh
	s.dtVoiceMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- sample:
	default:
	}
}

// MarkDingTalkVoiceExcluded records a StarHelm-originated reply (sent, copied, or AI-polished)
// in the persistent exclusion ledger and retroactively removes any matching entry from the sample bank,
// preventing feedback-loop overfitting when DingTalk echoes the message on stream or history scans.
func (s *Scheduler) MarkDingTalkVoiceExcluded(ctx context.Context, msgID, text string) {
	id := strings.TrimSpace(msgID)
	key := sources.VoiceSampleExclusionKey(text)
	if id == "" && key == "" {
		return
	}
	s.dtVoiceMu.Lock()
	defer s.dtVoiceMu.Unlock()
	if err := s.ensureVoiceCacheLocked(ctx); err != nil {
		return
	}

	excl := append([]string(nil), s.dtVoiceExcluded...)
	changed := false
	if id != "" && !s.dtVoiceExcludedSet[id] {
		excl = append(excl, id)
		changed = true
	}
	if key != "" && !s.dtVoiceExcludedSet[key] {
		excl = append(excl, key)
		changed = true
	}
	if changed {
		_ = s.persistVoiceExcludedLocked(ctx, excl)
	}

	// Retroactively soft-delete if a stream echo somehow raced ahead before MarkDingTalkVoiceExcluded ran
	// so tombstones propagate cleanly across multi-host sync without resurrecting excluded samples.
	if len(s.dtVoiceSamples) > 0 {
		updated := make([]domain.DingTalkVoiceSample, len(s.dtVoiceSamples))
		copy(updated, s.dtVoiceSamples)
		now := time.Now().UTC()
		purged := false
		for i := range updated {
			if updated[i].DeletedAt != nil {
				continue
			}
			if (id != "" && updated[i].ID == id) || (key != "" && sources.VoiceSampleExclusionKey(updated[i].Text) == key) {
				tCopy := now
				updated[i].DeletedAt = &tCopy
				purged = true
			}
		}
		if purged {
			_ = s.persistVoiceSamplesLocked(ctx, updated)
		}
	}
}

// RecordDingTalkVoiceSample saves a cleaned self-authored DingTalk message into the local rolling sample bank.
// Returns true if a new unique sample was appended.
func (s *Scheduler) RecordDingTalkVoiceSample(ctx context.Context, sample domain.DingTalkVoiceSample) bool {
	return s.recordDingTalkVoiceSamples(ctx, []domain.DingTalkVoiceSample{sample}) > 0
}

func (s *Scheduler) recordDingTalkVoiceSamples(ctx context.Context, incoming []domain.DingTalkVoiceSample) int {
	if len(incoming) == 0 {
		return 0
	}
	// Pre-clean outside lock so noise messages never acquire dtVoiceMu or hit SQLite
	type preCleaned struct {
		sample  domain.DingTalkVoiceSample
		cleaned string
		exclKey string
	}
	ready := make([]preCleaned, 0, len(incoming))
	for _, inc := range incoming {
		cleaned, ok := sources.CleanDingTalkVoiceSampleText(inc.Text)
		if !ok {
			continue
		}
		ready = append(ready, preCleaned{
			sample:  inc,
			cleaned: cleaned,
			exclKey: sources.VoiceSampleExclusionKey(cleaned),
		})
	}
	if len(ready) == 0 {
		return 0
	}

	s.dtVoiceMu.Lock()
	defer s.dtVoiceMu.Unlock()
	if err := s.ensureVoiceCacheLocked(ctx); err != nil {
		return 0
	}

	existing := append([]domain.DingTalkVoiceSample(nil), s.dtVoiceSamples...)
	byID := make(map[string]int, len(existing))
	byText := make(map[string]bool, len(existing))
	for i, it := range existing {
		if it.ID != "" {
			byID[it.ID] = i
		}
		if it.DeletedAt == nil {
			if t := strings.ToLower(strings.TrimSpace(it.Text)); t != "" {
				byText[t] = true
			}
		}
	}

	added := 0
	for _, item := range ready {
		inc := item.sample
		convType := strings.ToLower(strings.TrimSpace(inc.ConvType))
		if convType != "dm" {
			convType = "group"
		}
		id := strings.TrimSpace(inc.ID)
		if id != "" && s.dtVoiceExcludedSet[id] {
			continue
		}
		if item.exclKey != "" && s.dtVoiceExcludedSet[item.exclKey] {
			continue
		}
		if id == "" {
			id = sources.VoiceSampleHash(convType, item.cleaned)
		}
		normKey := strings.ToLower(item.cleaned)
		if idx, hasID := byID[id]; hasID {
			if existing[idx].DeletedAt == nil {
				continue
			}
			// Do not resurrect previously soft-deleted samples from older history scans.
			continue
		}
		if byText[normKey] {
			continue
		}
		sentAt := inc.SentAt
		if sentAt.IsZero() {
			sentAt = time.Now().UTC()
		}
		existing = append(existing, domain.DingTalkVoiceSample{
			ID:       id,
			Text:     item.cleaned,
			ConvType: convType,
			ConvName: strings.TrimSpace(inc.ConvName),
			Source:   strings.TrimSpace(inc.Source),
			SentAt:   sentAt.UTC(),
		})
		byID[id] = len(existing) - 1
		byText[normKey] = true
		added++
	}
	if added == 0 {
		return 0
	}
	if err := s.persistVoiceSamplesLocked(ctx, existing); err != nil {
		return 0
	}
	return added
}

// GetDingTalkVoiceProfile returns the current learned DingTalk personal voice profile in O(1) from
// in-memory cache (loaded once from SQLite), plus live sample count & learning state.
func (s *Scheduler) GetDingTalkVoiceProfile(ctx context.Context) domain.DingTalkVoiceProfile {
	s.dtVoiceMu.Lock()
	_ = s.ensureVoiceCacheLocked(ctx)
	prof := s.dtVoiceProfile
	sampleCnt := len(s.activeVoiceSamplesLocked())
	s.dtVoiceMu.Unlock()
	prof.SampleCount = sampleCnt
	prof.Learning = s.dtVoiceLearning.Load()
	return prof
}

// getVoiceSamplesSnapshot returns a shallow copy of active cached voice samples for read-only synthesis.
func (s *Scheduler) getVoiceSamplesSnapshot(ctx context.Context) []domain.DingTalkVoiceSample {
	s.dtVoiceMu.Lock()
	_ = s.ensureVoiceCacheLocked(ctx)
	out := s.activeVoiceSamplesLocked()
	s.dtVoiceMu.Unlock()
	return out
}

// ClearDingTalkVoiceProfile soft-deletes all learned DingTalk voice samples and clears the distilled profile
// while preserving the StarHelm reply exclusion ledger and tombstones for multi-host sync.
func (s *Scheduler) ClearDingTalkVoiceProfile(ctx context.Context) (domain.DingTalkVoiceProfile, error) {
	if s.store == nil {
		return domain.DingTalkVoiceProfile{}, errors.New("store not initialized")
	}
	s.dtVoiceEpoch.Add(1)
	s.dtVoiceMu.Lock()
	_ = s.ensureVoiceCacheLocked(ctx)
	now := time.Now().UTC()
	tombstoned := make([]domain.DingTalkVoiceSample, len(s.dtVoiceSamples))
	copy(tombstoned, s.dtVoiceSamples)
	for i := range tombstoned {
		if tombstoned[i].DeletedAt == nil {
			tCopy := now
			tombstoned[i].DeletedAt = &tCopy
		}
	}
	if err := s.persistVoiceSamplesLocked(ctx, tombstoned); err != nil {
		s.dtVoiceMu.Unlock()
		return s.GetDingTalkVoiceProfile(ctx), err
	}
	if err := s.persistVoiceProfileLocked(ctx, domain.DingTalkVoiceProfile{UpdatedAt: now}); err != nil {
		s.dtVoiceMu.Unlock()
		return s.GetDingTalkVoiceProfile(ctx), err
	}
	s.dtVoiceMu.Unlock()
	s.emit("state:changed", nil)
	return domain.DingTalkVoiceProfile{}, nil
}

// collectDingTalkVoiceHistory pulls recent self-authored messages across active DingTalk DMs & groups via dws
// using a bounded 4-worker pool and persists any collected samples even if the scan deadline expires mid-way.
func (s *Scheduler) collectDingTalkVoiceHistory(ctx context.Context, cfg domain.AppSettings, lookbackDays int, maxConvs int) (int, error) {
	if sources.FindDWSBinary(cfg.DWSPath) == "" {
		return 0, errors.New("未检测到本机 dws CLI")
	}
	if lookbackDays <= 0 {
		lookbackDays = 14
	}
	if maxConvs <= 0 {
		maxConvs = 15
	}
	since := time.Now().Add(-time.Duration(lookbackDays) * 24 * time.Hour)
	convs, err := sources.FetchDingTalkRecentConversations(ctx, cfg, since)
	if err != nil {
		return 0, err
	}
	if len(convs) == 0 {
		return 0, nil
	}

	ignoredGroups := make(map[string]bool, len(cfg.DingTalkIgnoreGroups))
	for _, g := range cfg.DingTalkIgnoreGroups {
		if nm := strings.ToLower(strings.TrimSpace(g)); nm != "" {
			ignoredGroups[nm] = true
		}
	}

	targets := make([]sources.DingTalkConversationSummary, 0, min(maxConvs, len(convs)))
	for _, c := range convs {
		cid := strings.TrimSpace(c.CID)
		name := strings.TrimSpace(c.Name)
		if cid == "" && name == "" {
			continue
		}
		if name != "" && ignoredGroups[strings.ToLower(name)] {
			continue
		}
		targets = append(targets, c)
		if len(targets) >= maxConvs {
			break
		}
	}
	if len(targets) == 0 {
		return 0, nil
	}

	workers := 4
	if len(targets) < workers {
		workers = len(targets)
	}
	jobs := make(chan sources.DingTalkConversationSummary, len(targets))
	for _, c := range targets {
		jobs <- c
	}
	close(jobs)

	var (
		mu          sync.Mutex
		collected   []domain.DingTalkVoiceSample
		failedCount int
		lastErr     error
		wg          sync.WaitGroup
	)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for c := range jobs {
				if ctx.Err() != nil {
					return
				}
				cid := strings.TrimSpace(c.CID)
				name := strings.TrimSpace(c.Name)
				msgs, mErr := sources.FetchDingTalkContextMessagesErr(ctx, cfg, cid, name, 30, since)
				if mErr != nil {
					mu.Lock()
					failedCount++
					lastErr = mErr
					mu.Unlock()
					continue
				}
				convType := "group"
				if strings.EqualFold(strings.TrimSpace(c.Type), "direct") || strings.EqualFold(strings.TrimSpace(c.Type), "dm") {
					convType = "dm"
				}
				var local []domain.DingTalkVoiceSample
				for _, m := range msgs {
					if !m.IsSelf || m.IsBot {
						continue
					}
					sentAt := time.Now().UTC()
					if parsedTS, ok := sources.ParseDingTalkTime(m.CreatedAt); ok {
						sentAt = parsedTS.UTC()
					}
					local = append(local, domain.DingTalkVoiceSample{
						ID:       strings.TrimSpace(m.MsgID),
						Text:     m.Text,
						ConvType: convType,
						ConvName: name,
						Source:   "poll",
						SentAt:   sentAt,
					})
				}
				if len(local) > 0 {
					mu.Lock()
					collected = append(collected, local...)
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()

	if len(collected) == 0 && failedCount > 0 && lastErr != nil {
		return 0, lastErr
	}
	// Persist partial results using a detached DB context so an expired scanCtx never drops collected samples
	added := s.recordDingTalkVoiceSamples(context.WithoutCancel(ctx), collected)
	return added, nil
}

// LearnDingTalkVoiceProfile scans recent DingTalk self-authored messages (when dws is available)
// and distills a fresh personal communication style profile via AI (or local stats fallback).
func (s *Scheduler) LearnDingTalkVoiceProfile(ctx context.Context, force bool) (domain.DingTalkVoiceProfile, error) {
	if !s.dtVoiceLearning.CompareAndSwap(false, true) {
		return s.GetDingTalkVoiceProfile(ctx), errors.New("正在学习你的钉钉口吻，请稍候")
	}
	epoch := s.dtVoiceEpoch.Load()
	defer func() {
		s.dtVoiceLearning.Store(false)
		s.emit("state:changed", nil)
	}()
	s.emit("state:changed", nil)

	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		p := s.GetDingTalkVoiceProfile(ctx)
		p.Learning = false
		return p, err
	}

	// Best-effort history scan from recent DingTalk conversations via dws
	var collectErr error
	if !s.dtVoiceSkipHistoryScan && sources.FindDWSBinary(cfg.DWSPath) != "" {
		scanCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		_, collectErr = s.collectDingTalkVoiceHistory(scanCtx, cfg, 14, 15)
		cancel()
	}

	s.dtVoiceMu.Lock()
	if loadErr := s.ensureVoiceCacheLocked(ctx); loadErr != nil {
		s.dtVoiceMu.Unlock()
		return domain.DingTalkVoiceProfile{}, loadErr
	}
	samples := s.activeVoiceSamplesLocked()
	prev := s.dtVoiceProfile
	s.dtVoiceMu.Unlock()

	if s.dtVoiceEpoch.Load() != epoch || s.quitting.Load() {
		p := s.GetDingTalkVoiceProfile(ctx)
		p.Learning = false
		return p, nil
	}

	if len(samples) < 3 {
		prev.SampleCount = len(samples)
		prev.LastCollectAt = time.Now().UTC()
		prev.Learning = false
		if len(samples) == 0 && collectErr != nil {
			prev.LastError = "采集钉钉历史发言失败：" + collectErr.Error()
		} else if len(samples) == 0 {
			prev.LastError = "暂未采集到本人的钉钉发言记录（请确认已在钉钉设置中配置本机 dws 或本人别名，并在钉钉里发过消息）"
		} else {
			prev.LastError = fmt.Sprintf("本人真实钉钉发言样本不足（需至少 3 条，当前 %d 条），请正常在钉钉沟通后再学习", len(samples))
		}
		s.dtVoiceMu.Lock()
		if s.dtVoiceEpoch.Load() == epoch {
			_ = s.persistVoiceProfileLocked(ctx, prev)
		}
		s.dtVoiceMu.Unlock()
		return prev, errors.New(prev.LastError)
	}

	// Skip redundant AI re-distillation on scheduled background runs when sample fingerprint is unchanged
	curFP := sources.VoiceSamplesFingerprint(samples)
	if !force && prev.Ready && prev.LastSampleFingerprint != "" && prev.LastSampleFingerprint == curFP && time.Since(prev.UpdatedAt) < 7*24*time.Hour {
		prev.SampleCount = len(samples)
		prev.LastCollectAt = time.Now().UTC()
		prev.Learning = false
		s.dtVoiceMu.Lock()
		if s.dtVoiceEpoch.Load() == epoch {
			_ = s.persistVoiceProfileLocked(ctx, prev)
		}
		s.dtVoiceMu.Unlock()
		return prev, nil
	}

	s.mu.Lock()
	stations := append([]domain.StationProbe(nil), s.stations...)
	s.mu.Unlock()

	prof, distillErr := sources.DistillDingTalkVoiceProfile(ctx, cfg, samples, stations)
	if distillErr != nil {
		p := s.GetDingTalkVoiceProfile(ctx)
		p.Learning = false
		return p, distillErr
	}
	prof.SampleCount = len(samples)
	prof.LastSampleFingerprint = curFP
	prof.LastCollectAt = time.Now().UTC()
	prof.Learning = false

	// Do not resurrect profile if user clicked Reset while distillation was in flight
	if s.dtVoiceEpoch.Load() != epoch || s.quitting.Load() {
		p := s.GetDingTalkVoiceProfile(ctx)
		p.Learning = false
		return p, nil
	}
	s.dtVoiceMu.Lock()
	if s.dtVoiceEpoch.Load() == epoch {
		_ = s.persistVoiceProfileLocked(ctx, prof)
	}
	s.dtVoiceMu.Unlock()
	return prof, nil
}

// maybeAutoLearnDingTalkVoice runs inside RunBackgroundLoops to periodically refresh the user's
// DingTalk communication style without blocking startup or normal syncs.
func (s *Scheduler) maybeAutoLearnDingTalkVoice(ctx context.Context, now time.Time) {
	if s.quitting.Load() || s.dwsInstalling.Load() || s.dtVoiceLearning.Load() {
		return
	}
	// Fast O(1) backoff check BEFORE any settings load or filesystem probe
	s.dtVoiceMu.Lock()
	lastKick := s.dtVoiceLastAutoKick
	s.dtVoiceMu.Unlock()
	if !lastKick.IsZero() && now.Sub(lastKick) < 30*time.Minute {
		return
	}

	cfg, err := s.store.LoadSettings(ctx)
	if err != nil || !cfg.DingTalkVoiceLearnEnabled {
		return
	}
	intervalHours := cfg.DingTalkVoiceLearnIntervalHours
	if intervalHours <= 0 {
		return // manual-only
	}
	interval := time.Duration(intervalHours) * time.Hour

	prof := s.GetDingTalkVoiceProfile(ctx)
	lastAttempt := prof.LastCollectAt
	if prof.UpdatedAt.After(lastAttempt) {
		lastAttempt = prof.UpdatedAt
	}
	if !lastAttempt.IsZero() && now.Sub(lastAttempt) < interval {
		return
	}
	// If never learned and neither dws nor any samples exist yet, stamp backoff for 30 minutes
	if !prof.Ready && prof.SampleCount == 0 && sources.FindDWSBinary(cfg.DWSPath) == "" {
		s.dtVoiceMu.Lock()
		s.dtVoiceLastAutoKick = now
		s.dtVoiceMu.Unlock()
		return
	}
	var voiceLeaseTok *domain.SyncLeaseToken
	if coord := s.activeSyncCoord(); coord != nil {
		lCtx, lCancel := context.WithTimeout(ctx, 5*time.Second)
		tok, won, lErr := coord.AcquireLease(lCtx, "worker:dingtalk_voice", "dingtalk_voice", 5*time.Minute)
		lCancel()
		if !won || lErr != nil {
			return
		}
		voiceLeaseTok = tok
	}

	s.dtVoiceMu.Lock()
	s.dtVoiceLastAutoKick = now
	s.dtVoiceMu.Unlock()

	go func() {
		if voiceLeaseTok != nil {
			defer func() {
				if coord := s.activeSyncCoord(); coord != nil {
					rCtx, rCancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer rCancel()
					_ = coord.ReleaseLease(rCtx, voiceLeaseTok)
				}
			}()
		}
		lCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		_, _ = s.LearnDingTalkVoiceProfile(lCtx, false)
	}()
}
