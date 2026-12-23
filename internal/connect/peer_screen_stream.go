package connect

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"starhelm/internal/connectproto"
)

// PeerScreenFrameHandler receives real-time decrypted terminal screen frames pushed from a remote desktop host.
type PeerScreenFrameHandler func(localTaskID string, payload map[string]any)

type peerScreenWatchSpec struct {
	targetHostID string
	localTaskID  string
	remoteTaskID string
	syncKey      string
	onFrame      PeerScreenFrameHandler
}

type peerScreenWatcher struct {
	mgr *Manager

	mu            sync.Mutex
	spec          *peerScreenWatchSpec
	activeHostID  string
	activeTaskID  string
	streamAcked   bool
	lastFrameAt   time.Time
	cancel        context.CancelFunc
	done          chan struct{}
	ctrlCh        chan connectproto.MobileWSEvent
	wakeCh        chan struct{}
	gen           uint64
}

func (m *Manager) ensurePeerScreenWatcherLocked() *peerScreenWatcher {
	if m.peerScreen == nil {
		m.peerScreen = &peerScreenWatcher{mgr: m}
	}
	return m.peerScreen
}

// WatchRemoteTaskScreen subscribes to real-time E2EE terminal screen frames from targetHostID
// over a persistent StarHelm Connect WebSocket (LAN > Tailscale > Relay). When already connected
// to the same targetHostID, switching tasks sends an encrypted `watch_task` control frame with
// zero re-handshake overhead. Falls back cleanly (RemoteScreenStreamActive == false) if the
// remote host is offline or runs an older version that does not acknowledge `watch_task`.
func (m *Manager) WatchRemoteTaskScreen(ctx context.Context, targetHostID, localTaskID, remoteTaskID, syncKey string, onFrame PeerScreenFrameHandler) {
	if m == nil || m.closed.Load() {
		return
	}
	targetHostID = strings.TrimSpace(targetHostID)
	localTaskID = strings.TrimSpace(localTaskID)
	remoteTaskID = strings.TrimSpace(remoteTaskID)
	syncKey = strings.TrimSpace(syncKey)
	if targetHostID == "" || localTaskID == "" || (remoteTaskID == "" && syncKey == "") || onFrame == nil {
		m.StopRemoteTaskScreenWatch()
		return
	}
	if remoteTaskID == "" {
		remoteTaskID = localTaskID
	}

	m.peerScreenMu.Lock()
	w := m.ensurePeerScreenWatcherLocked()
	m.peerScreenMu.Unlock()

	w.watch(peerScreenWatchSpec{
		targetHostID: targetHostID,
		localTaskID:  localTaskID,
		remoteTaskID: remoteTaskID,
		syncKey:      syncKey,
		onFrame:      onFrame,
	})
}

// StopRemoteTaskScreenWatch stops any active remote terminal WebSocket stream and releases
// the remote host's focus-boost watch slot.
func (m *Manager) StopRemoteTaskScreenWatch() {
	if m == nil {
		return
	}
	m.peerScreenMu.Lock()
	w := m.peerScreen
	m.peerScreenMu.Unlock()
	if w != nil {
		w.stop()
	}
}

// PokeRemoteTaskScreenWatch immediately wakes a disconnected/backing-off remote screen WS loop
// (e.g. right after sending terminal input) so live output resumes without waiting for retry backoff.
func (m *Manager) PokeRemoteTaskScreenWatch(localTaskID string) {
	if m == nil || m.closed.Load() {
		return
	}
	m.peerScreenMu.Lock()
	w := m.peerScreen
	m.peerScreenMu.Unlock()
	if w != nil {
		w.poke(strings.TrimSpace(localTaskID))
	}
}

func (w *peerScreenWatcher) poke(localTaskID string) {
	w.mu.Lock()
	ch := w.wakeCh
	match := w.spec != nil && (localTaskID == "" || w.spec.localTaskID == localTaskID)
	acked := w.streamAcked
	w.mu.Unlock()
	if match && !acked && ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// RemoteScreenStreamActive reports whether a live, server-acknowledged peer WebSocket screen
// push stream is currently active for localTaskID.
func (m *Manager) RemoteScreenStreamActive(localTaskID string) bool {
	if m == nil || strings.TrimSpace(localTaskID) == "" {
		return false
	}
	m.peerScreenMu.Lock()
	w := m.peerScreen
	m.peerScreenMu.Unlock()
	if w == nil {
		return false
	}
	return w.isActiveFor(strings.TrimSpace(localTaskID))
}

func (w *peerScreenWatcher) isActiveFor(localTaskID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.spec == nil || !w.streamAcked {
		return false
	}
	return w.spec.localTaskID == localTaskID
}

func (w *peerScreenWatcher) watch(next peerScreenWatchSpec) {
	w.mu.Lock()
	sameHost := w.cancel != nil && w.spec != nil && strings.EqualFold(w.activeHostID, next.targetHostID)
	sameTask := sameHost && w.spec.localTaskID == next.localTaskID && w.spec.remoteTaskID == next.remoteTaskID && w.spec.syncKey == next.syncKey
	if sameTask {
		w.spec.onFrame = next.onFrame
		w.mu.Unlock()
		return
	}
	if sameHost && w.ctrlCh != nil {
		cp := next
		w.spec = &cp
		w.activeTaskID = next.localTaskID
		w.streamAcked = false
		ch := w.ctrlCh
		w.mu.Unlock()
		ev := connectproto.MobileWSEvent{
			Type: "watch_task",
			Payload: map[string]any{
				"taskId":  next.remoteTaskID,
				"syncKey": next.syncKey,
			},
			TsMs: w.mgr.nowMs(),
		}
		select {
		case ch <- ev:
		default:
			// Control buffer saturated: restart cleanly so watch switch is never lost.
			w.restart(next)
		}
		return
	}
	w.mu.Unlock()
	w.restart(next)
}

func (w *peerScreenWatcher) restart(next peerScreenWatchSpec) {
	w.mu.Lock()
	if w.cancel != nil {
		w.cancel()
	}
	w.gen++
	gen := w.gen
	cp := next
	w.spec = &cp
	w.activeHostID = next.targetHostID
	w.activeTaskID = next.localTaskID
	w.streamAcked = false
	w.lastFrameAt = time.Time{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	ctrlCh := make(chan connectproto.MobileWSEvent, 16)
	wakeCh := make(chan struct{}, 1)
	w.cancel = cancel
	w.done = done
	w.ctrlCh = ctrlCh
	w.wakeCh = wakeCh
	w.mu.Unlock()

	go w.runLoop(ctx, gen, next.targetHostID, ctrlCh, wakeCh, done)
}

func (w *peerScreenWatcher) stop() {
	w.mu.Lock()
	cancel := w.cancel
	ctrlCh := w.ctrlCh
	w.gen++
	w.spec = nil
	w.activeHostID = ""
	w.activeTaskID = ""
	w.streamAcked = false
	w.cancel = nil
	w.ctrlCh = nil
	w.wakeCh = nil
	w.mu.Unlock()

	if ctrlCh != nil {
		select {
		case ctrlCh <- connectproto.MobileWSEvent{
			Type:    "watch_task",
			Payload: map[string]any{"taskId": "", "syncKey": ""},
			TsMs:    w.mgr.nowMs(),
		}:
		default:
		}
	}
	if cancel != nil {
		cancel()
	}
}

func httpBaseToWSBase(baseURL string) (string, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if err != nil {
		return "", err
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	case "wss", "ws":
	default:
		return "", errors.New("unsupported peer route scheme")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func (w *peerScreenWatcher) currentSpec() (peerScreenWatchSpec, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.spec == nil {
		return peerScreenWatchSpec{}, false
	}
	return *w.spec, true
}

func (w *peerScreenWatcher) runLoop(ctx context.Context, gen uint64, targetHostID string, ctrlCh chan connectproto.MobileWSEvent, wakeCh chan struct{}, done chan struct{}) {
	defer close(done)
	defer func() {
		w.mu.Lock()
		if w.gen == gen {
			w.streamAcked = false
			w.cancel = nil
			w.ctrlCh = nil
			w.wakeCh = nil
		}
		w.mu.Unlock()
	}()

	backoff := 500 * time.Millisecond
	for {
		if ctx.Err() != nil || w.mgr.closed.Load() {
			return
		}
		startedAt := time.Now()
		acked, err := w.runOneSession(ctx, gen, targetHostID, ctrlCh)
		if ctx.Err() != nil || w.mgr.closed.Load() {
			return
		}
		w.mu.Lock()
		if w.gen == gen {
			w.streamAcked = false
		}
		w.mu.Unlock()

		// If the session stayed healthy for >5s, reconnect rapidly (500ms); otherwise cap at 4s.
		if acked && time.Since(startedAt) > 5*time.Second {
			backoff = 500 * time.Millisecond
		} else if err != nil {
			if backoff < 4*time.Second {
				backoff = min(backoff*2, 4*time.Second)
			}
		}

		tm := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			tm.Stop()
			return
		case <-wakeCh:
			tm.Stop()
			backoff = 500 * time.Millisecond
		case <-tm.C:
		}
	}
}

func (w *peerScreenWatcher) runOneSession(ctx context.Context, gen uint64, targetHostID string, ctrlCh chan connectproto.MobileWSEvent) (bool, error) {
	spec, ok := w.currentSpec()
	if !ok {
		return false, context.Canceled
	}
	target, _, err := w.mgr.resolvePeerTarget(ctx, targetHostID)
	if err != nil {
		return false, err
	}
	client := w.mgr.getOrCreatePeerClient(ctx)
	if client == nil {
		return false, errors.New("peer client unavailable")
	}

	wsHTTPClient := &http.Client{Timeout: 0}
	if client.httpClient != nil && client.httpClient.Transport != nil {
		wsHTTPClient.Transport = client.httpClient.Transport
	}

	var wsConn *websocket.Conn
	var sess *peerCachedSession

	for attempt := 0; attempt < 2; attempt++ {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		hsCtx, hsCancel := context.WithTimeout(ctx, 6*time.Second)
		hid, s, sErr := client.establishWSSession(hsCtx, target)
		hsCancel()
		if sErr != nil {
			return false, sErr
		}
		wsBase, uErr := httpBaseToWSBase(s.baseURL)
		if uErr != nil {
			return false, uErr
		}
		q := url.Values{}
		q.Set("sid", s.sessionID)
		if spec.remoteTaskID != "" {
			q.Set("watchTaskId", spec.remoteTaskID)
		}
		if spec.syncKey != "" {
			q.Set("watchSyncKey", spec.syncKey)
		}
		wsURL := wsBase + "/ws?" + q.Encode()

		hdr := make(http.Header)
		hdr.Set("Authorization", "Bearer "+s.token)
		// Sign edge auth headers so Relay /h/<hostId>/ws admits the peer WebSocket upgrade cleanly.
		dummyReq := &http.Request{Header: hdr}
		client.signEdgeHeaders(dummyReq, hid, client.nowMsForTarget(hid))

		dialCtx, dialCancel := context.WithTimeout(ctx, 8*time.Second)
		conn, resp, dErr := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
			HTTPClient: wsHTTPClient,
			HTTPHeader: hdr,
		})
		dialCancel()
		if dErr == nil {
			wsConn = conn
			sess = s
			break
		}
		statusCode := 0
		if resp != nil {
			statusCode = resp.StatusCode
			if resp.Body != nil {
				_ = resp.Body.Close()
			}
		}
		if statusCode == http.StatusUnauthorized && attempt == 0 {
			continue
		}
		return false, dErr
	}
	if wsConn == nil || sess == nil {
		return false, errors.New("peer ws dial failed")
	}
	defer func() {
		_ = wsConn.CloseNow()
	}()
	wsConn.SetReadLimit(connectproto.MaxFramePayloadBytes * 2)

	sessCtx, sessCancel := context.WithCancel(ctx)
	defer sessCancel()

	var writeMu sync.Mutex
	var nextC2S uint64
	sendEncrypted := func(ev connectproto.MobileWSEvent) error {
		raw, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		nextC2S++
		seq := nextC2S
		nonce := connectproto.CounterNonce(connectproto.DirClientToServer, seq)
		var ct []byte
		if sess.txAEAD != nil {
			ct, err = connectproto.EncryptWithAEAD(sess.txAEAD, nonce, raw, []byte(sess.sessionID))
		} else {
			ct, err = connectproto.EncryptAESGCM(sess.c2sKey, nonce, raw, []byte(sess.sessionID))
		}
		if err != nil {
			return err
		}
		frameBytes, err := json.Marshal(connectproto.EncryptedWSFrame{
			Seq:           seq,
			CiphertextB64: connectproto.EncodeB64(ct),
		})
		if err != nil {
			return err
		}
		wCtx, wCancel := context.WithTimeout(sessCtx, 8*time.Second)
		err = wsConn.Write(wCtx, websocket.MessageText, frameBytes)
		wCancel()
		return err
	}

	// Writer goroutine: 18s heartbeat pings + dynamic watch_task switches.
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		pingTk := time.NewTicker(18 * time.Second)
		defer pingTk.Stop()
		for {
			select {
			case <-sessCtx.Done():
				return
			case <-pingTk.C:
				if err := sendEncrypted(connectproto.MobileWSEvent{Type: "ping", TsMs: w.mgr.nowMs()}); err != nil {
					sessCancel()
					return
				}
			case ev := <-ctrlCh:
				if err := sendEncrypted(ev); err != nil {
					sessCancel()
					return
				}
			}
		}
	}()
	defer func() {
		sessCancel()
		<-writerDone
	}()

	// Reader loop: validate strict monotonic S2C nonces and dispatch live task:screen frames immediately.
	var lastS2C uint64
	acked := false
	for {
		rCtx, rCancel := context.WithTimeout(sessCtx, 35*time.Second)
		_, rawFrame, rErr := wsConn.Read(rCtx)
		rCancel()
		if rErr != nil {
			return acked, rErr
		}
		var frame connectproto.EncryptedWSFrame
		if err := json.Unmarshal(rawFrame, &frame); err != nil {
			return acked, err
		}
		if frame.Seq <= lastS2C {
			return acked, errors.New("peer ws out-of-order frame")
		}
		lastS2C = frame.Seq

		ct, err := connectproto.DecodeB64(frame.CiphertextB64)
		if err != nil {
			return acked, err
		}
		nonce := connectproto.CounterNonce(connectproto.DirServerToClient, frame.Seq)
		var pt []byte
		if sess.rxAEAD != nil {
			pt, err = connectproto.DecryptWithAEAD(sess.rxAEAD, nonce, ct, []byte(sess.sessionID))
		} else {
			pt, err = connectproto.DecryptAESGCM(sess.s2cKey, nonce, ct, []byte(sess.sessionID))
		}
		if err != nil {
			return acked, err
		}

		var ev connectproto.MobileWSEvent
		if err := json.Unmarshal(pt, &ev); err != nil {
			continue
		}
		switch ev.Type {
		case "ping":
			_ = sendEncrypted(connectproto.MobileWSEvent{Type: "pong", TsMs: w.mgr.nowMs()})
		case "pong":
		case "revoked":
			return acked, errors.New("peer session revoked")
		case "watch_ack":
			active := true
			if mp, ok := ev.Payload.(map[string]any); ok {
				if av, has := mp["active"].(bool); has {
					active = av
				}
			}
			w.mu.Lock()
			if w.gen == gen {
				w.streamAcked = active
				if active {
					acked = true
					w.lastFrameAt = time.Now()
				}
			}
			w.mu.Unlock()
		case "event":
			if ev.Event != "task:screen" {
				continue
			}
			curSpec, ok := w.currentSpec()
			if !ok || curSpec.onFrame == nil {
				continue
			}
			mp, ok := ev.Payload.(map[string]any)
			if !ok || mp == nil {
				continue
			}
			out := make(map[string]any, len(mp)+2)
			for k, v := range mp {
				out[k] = v
			}
			out["taskId"] = curSpec.localTaskID
			out["remoteStream"] = true
			w.mu.Lock()
			if w.gen == gen {
				w.streamAcked = true
				acked = true
				w.lastFrameAt = time.Now()
			}
			w.mu.Unlock()
			curSpec.onFrame(curSpec.localTaskID, out)
		}
	}
}
