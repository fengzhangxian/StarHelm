package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
)

const (
	kvDingTalkVoiceSamples  = "dingtalk_voice_samples_v1"
	kvDingTalkVoiceProfile  = "dingtalk_voice_profile_v1"
	kvDingTalkVoiceExcluded = "dingtalk_voice_excluded_v1"
	maxVoiceSamplesStored   = 180
	maxVoiceExcludedStored  = 400
)

func (s *Scheduler) loadVoiceSamplesLocked(ctx context.Context) []domain.DingTalkVoiceSample {
	raw, err := s.store.GetKV(ctx, kvDingTalkVoiceSamples)
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []domain.DingTalkVoiceSample
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

func (s *Scheduler) saveVoiceSamplesLocked(ctx context.Context, samples []domain.DingTalkVoiceSample) error {
	if len(samples) > maxVoiceSamplesStored {
		samples = samples[len(samples)-maxVoiceSamplesStored:]
	}
	raw, err := json.Marshal(samples)
	if err != nil {
		return err
	}
	return s.store.SetKV(ctx, kvDingTalkVoiceSamples, string(raw))
}

func (s *Scheduler) loadVoiceProfileLocked(ctx context.Context) domain.DingTalkVoiceProfile {
	raw, err := s.store.GetKV(ctx, kvDingTalkVoiceProfile)
	if err != nil || strings.TrimSpace(raw) == "" {
		return domain.DingTalkVoiceProfile{}
	}
	var out domain.DingTalkVoiceProfile
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return domain.DingTalkVoiceProfile{}
	}
	return out
}

func (s *Scheduler) saveVoiceProfileLocked(ctx context.Context, prof domain.DingTalkVoiceProfile) error {
	prof.Learning = false
	raw, err := json.Marshal(prof)
	if err != nil {
		return err
	}
	return s.store.SetKV(ctx, kvDingTalkVoiceProfile, string(raw))
}

func (s *Scheduler) loadVoiceExcludedLocked(ctx context.Context) []string {
	raw, err := s.store.GetKV(ctx, kvDingTalkVoiceExcluded)
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

func (s *Scheduler) saveVoiceExcludedLocked(ctx context.Context, keys []string) error {
	if len(keys) > maxVoiceExcludedStored {
		keys = keys[len(keys)-maxVoiceExcludedStored:]
	}
	raw, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	return s.store.SetKV(ctx, kvDingTalkVoiceExcluded, string(raw))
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

	excl := s.loadVoiceExcludedLocked(ctx)
	seen := make(map[string]bool, len(excl)+2)
	for _, k := range excl {
		seen[k] = true
	}
	changed := false
	if id != "" && !seen[id] {
		excl = append(excl, id)
		seen[id] = true
		changed = true
	}
	if key != "" && !seen[key] {
		excl = append(excl, key)
		seen[key] = true
		changed = true
	}
	if changed {
		_ = s.saveVoiceExcludedLocked(ctx, excl)
	}

	// Retroactively purge if a stream echo somehow raced ahead before MarkDingTalkVoiceExcluded ran
	existing := s.loadVoiceSamplesLocked(ctx)
	if len(existing) > 0 {
		filtered := existing[:0]
		purged := false
		for _, it := range existing {
			if (id != "" && it.ID == id) || (key != "" && sources.VoiceSampleExclusionKey(it.Text) == key) {
				purged = true
				continue
			}
			filtered = append(filtered, it)
		}
		if purged {
			_ = s.saveVoiceSamplesLocked(ctx, filtered)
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
	s.dtVoiceMu.Lock()
	defer s.dtVoiceMu.Unlock()

	excl := s.loadVoiceExcludedLocked(ctx)
	exclSet := make(map[string]bool, len(excl))
	for _, k := range excl {
		exclSet[k] = true
	}

	existing := s.loadVoiceSamplesLocked(ctx)
	byID := make(map[string]bool, len(existing))
	byText := make(map[string]bool, len(existing))
	for _, it := range existing {
		if it.ID != "" {
			byID[it.ID] = true
		}
		if t := strings.ToLower(strings.TrimSpace(it.Text)); t != "" {
			byText[t] = true
		}
	}

	added := 0
	for _, inc := range incoming {
		cleaned, ok := sources.CleanDingTalkVoiceSampleText(inc.Text)
		if !ok {
			continue
		}
		convType := strings.ToLower(strings.TrimSpace(inc.ConvType))
		if convType != "dm" {
			convType = "group"
		}
		id := strings.TrimSpace(inc.ID)
		if id != "" && exclSet[id] {
			continue
		}
		if exclKey := sources.VoiceSampleExclusionKey(cleaned); exclKey != "" && exclSet[exclKey] {
			continue
		}
		if id == "" {
			id = sources.VoiceSampleHash(convType, cleaned)
		}
		normKey := strings.ToLower(cleaned)
		if byID[id] || byText[normKey] {
			continue
		}
		sentAt := inc.SentAt
		if sentAt.IsZero() {
			sentAt = time.Now().UTC()
		}
		existing = append(existing, domain.DingTalkVoiceSample{
			ID:       id,
			Text:     cleaned,
			ConvType: convType,
			ConvName: strings.TrimSpace(inc.ConvName),
			Source:   strings.TrimSpace(inc.Source),
			SentAt:   sentAt.UTC(),
		})
		byID[id] = true
		byText[normKey] = true
		added++
	}
	if added == 0 {
		return 0
	}
	if len(existing) > maxVoiceSamplesStored {
		existing = existing[len(existing)-maxVoiceSamplesStored:]
	}
	if err := s.saveVoiceSamplesLocked(ctx, existing); err != nil {
		return 0
	}
	return added
}

// GetDingTalkVoiceProfile returns the current learned DingTalk personal voice profile plus live sample count & learning state.
func (s *Scheduler) GetDingTalkVoiceProfile(ctx context.Context) domain.DingTalkVoiceProfile {
	s.dtVoiceMu.Lock()
	prof := s.loadVoiceProfileLocked(ctx)
	samples := s.loadVoiceSamplesLocked(ctx)
	s.dtVoiceMu.Unlock()
	prof.SampleCount = len(samples)
	prof.Learning = s.dtVoiceLearning.Load()
	return prof
}

// ClearDingTalkVoiceProfile clears all learned DingTalk voice samples and the distilled profile.
func (s *Scheduler) ClearDingTalkVoiceProfile(ctx context.Context) (domain.DingTalkVoiceProfile, error) {
	s.dtVoiceMu.Lock()
	_ = s.store.SetKV(ctx, kvDingTalkVoiceSamples, "[]")
	_ = s.store.SetKV(ctx, kvDingTalkVoiceProfile, "{}")
	s.dtVoiceMu.Unlock()
	s.emit("state:changed", nil)
	return domain.DingTalkVoiceProfile{}, nil
}

// collectDingTalkVoiceHistory pulls recent self-authored messages across active DingTalk DMs & groups via dws.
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

	var collected []domain.DingTalkVoiceSample
	scanned := 0
	for _, c := range convs {
		if ctx.Err() != nil {
			break
		}
		cid := strings.TrimSpace(c.CID)
		name := strings.TrimSpace(c.Name)
		if cid == "" && name == "" {
			continue
		}
		if name != "" && ignoredGroups[strings.ToLower(name)] {
			continue
		}
		scanned++
		msgs, mErr := sources.FetchDingTalkContextMessagesErr(ctx, cfg, cid, name, 30, since)
		if mErr != nil {
			if scanned >= maxConvs {
				break
			}
			continue
		}
		convType := "group"
		if strings.EqualFold(strings.TrimSpace(c.Type), "direct") || strings.EqualFold(strings.TrimSpace(c.Type), "dm") {
			convType = "dm"
		}
		for _, m := range msgs {
			if !m.IsSelf || m.IsBot {
				continue
			}
			sentAt := time.Now().UTC()
			if parsedTS, ok := sources.ParseDingTalkTime(m.CreatedAt); ok {
				sentAt = parsedTS.UTC()
			}
			collected = append(collected, domain.DingTalkVoiceSample{
				ID:       strings.TrimSpace(m.MsgID),
				Text:     m.Text,
				ConvType: convType,
				ConvName: name,
				Source:   "poll",
				SentAt:   sentAt,
			})
		}
		if scanned >= maxConvs || len(collected) >= 120 {
			break
		}
	}
	added := s.recordDingTalkVoiceSamples(ctx, collected)
	return added, nil
}

// LearnDingTalkVoiceProfile scans recent DingTalk self-authored messages (when dws is available)
// and distills a fresh personal communication style profile via AI (or local stats fallback).
func (s *Scheduler) LearnDingTalkVoiceProfile(ctx context.Context, force bool) (domain.DingTalkVoiceProfile, error) {
	if !s.dtVoiceLearning.CompareAndSwap(false, true) {
		return s.GetDingTalkVoiceProfile(ctx), errors.New("正在学习你的钉钉口吻，请稍候")
	}
	defer func() {
		s.dtVoiceLearning.Store(false)
		s.emit("state:changed", nil)
	}()
	s.emit("state:changed", nil)

	cfg, err := s.store.LoadSettings(ctx)
	if err != nil {
		return s.GetDingTalkVoiceProfile(ctx), err
	}

	// Best-effort history scan from recent DingTalk conversations via dws
	var collectErr error
	if !s.dtVoiceSkipHistoryScan && sources.FindDWSBinary(cfg.DWSPath) != "" {
		scanCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		_, collectErr = s.collectDingTalkVoiceHistory(scanCtx, cfg, 14, 15)
		cancel()
	}

	s.dtVoiceMu.Lock()
	samples := s.loadVoiceSamplesLocked(ctx)
	prev := s.loadVoiceProfileLocked(ctx)
	s.dtVoiceMu.Unlock()

	if len(samples) == 0 {
		prev.SampleCount = 0
		prev.LastCollectAt = time.Now().UTC()
		if collectErr != nil {
			prev.LastError = "采集钉钉历史发言失败：" + collectErr.Error()
		} else {
			prev.LastError = "暂未采集到本人的钉钉发言记录（请确认已在钉钉设置中配置本机 dws 或本人别名，并在钉钉里发过消息）"
		}
		s.dtVoiceMu.Lock()
		_ = s.saveVoiceProfileLocked(ctx, prev)
		s.dtVoiceMu.Unlock()
		return prev, errors.New(prev.LastError)
	}

	// Skip redundant AI re-distillation on scheduled background runs when nothing new arrived
	if !force && prev.Ready && prev.LearnedSampleCount == len(samples) && time.Since(prev.UpdatedAt) < 7*24*time.Hour {
		prev.SampleCount = len(samples)
		prev.LastCollectAt = time.Now().UTC()
		s.dtVoiceMu.Lock()
		_ = s.saveVoiceProfileLocked(ctx, prev)
		s.dtVoiceMu.Unlock()
		return prev, nil
	}

	s.mu.Lock()
	stations := append([]domain.StationProbe(nil), s.stations...)
	s.mu.Unlock()

	prof, distillErr := sources.DistillDingTalkVoiceProfile(ctx, cfg, samples, stations)
	if distillErr != nil {
		return s.GetDingTalkVoiceProfile(ctx), distillErr
	}
	prof.SampleCount = len(samples)
	prof.LastCollectAt = time.Now().UTC()

	s.dtVoiceMu.Lock()
	_ = s.saveVoiceProfileLocked(ctx, prof)
	s.dtVoiceMu.Unlock()
	return prof, nil
}

// maybeAutoLearnDingTalkVoice runs inside RunBackgroundLoops to periodically refresh the user's
// DingTalk communication style without blocking startup or normal syncs.
func (s *Scheduler) maybeAutoLearnDingTalkVoice(ctx context.Context, now time.Time) {
	if s.quitting.Load() || s.dwsInstalling.Load() || s.dtVoiceLearning.Load() {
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
	// If never learned and neither dws nor any samples exist yet, back off for 30 minutes
	if !prof.Ready && prof.SampleCount == 0 && sources.FindDWSBinary(cfg.DWSPath) == "" {
		return
	}
	if !s.dtVoiceLastAutoKick.IsZero() && now.Sub(s.dtVoiceLastAutoKick) < 30*time.Minute {
		return
	}
	s.dtVoiceLastAutoKick = now

	go func() {
		lCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
		defer cancel()
		_, _ = s.LearnDingTalkVoiceProfile(lCtx, false)
	}()
}
