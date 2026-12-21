package sources

import (
	"strings"
	"testing"

	"starhelm/internal/domain"
)

func TestWave38BuildDWSAttachmentArgsGroupNoSilentRefConvFallback(t *testing.T) {
	req := domain.DingTalkReplyRequest{
		TargetMode: "group",
		Target:     "研发群B",
		TargetID:   "",
		RefConvID:  "cidOrig",
		Quote:      false,
	}

	fileArgs, fileMethod, err := BuildDWSAttachmentArgs(req, "spec.pdf", false)
	if err != nil {
		t.Fatalf("unexpected error for group file: %v", err)
	}
	joinedFile := strings.Join(fileArgs, " ")
	if fileMethod != "dws_group_file" {
		t.Fatalf("expected dws_group_file, got %q", fileMethod)
	}
	if !strings.Contains(joinedFile, "--chat-query 研发群B") {
		t.Fatalf("expected --chat-query 研发群B, got %s", joinedFile)
	}
	if strings.Contains(joinedFile, "cidOrig") || strings.Contains(joinedFile, "--group") {
		t.Fatalf("must not silently fall back to RefConvID cidOrig, got %s", joinedFile)
	}

	imgArgs, imgMethod, err := BuildDWSAttachmentArgs(req, "shot.png", true)
	if err != nil {
		t.Fatalf("unexpected error for group image: %v", err)
	}
	joinedImg := strings.Join(imgArgs, " ")
	if imgMethod != "dws_group_image" || !strings.Contains(joinedImg, "--chat-query 研发群B") || strings.Contains(joinedImg, "cidOrig") {
		t.Fatalf("unexpected group image args: method=%s args=%s", imgMethod, joinedImg)
	}

	// Quote=true without RefMsgID must also NOT fall back to RefConvID when explicit Target is set.
	reqNoRefMsg := req
	reqNoRefMsg.Quote = true
	reqNoRefMsg.RefMsgID = ""
	noRefArgs, _, err := BuildDWSAttachmentArgs(reqNoRefMsg, "spec.pdf", false)
	if err != nil {
		t.Fatalf("unexpected error when Quote=true without RefMsgID: %v", err)
	}
	joinedNoRef := strings.Join(noRefArgs, " ")
	if !strings.Contains(joinedNoRef, "--chat-query 研发群B") || strings.Contains(joinedNoRef, "cidOrig") {
		t.Fatalf("expected --chat-query without cidOrig fallback when RefMsgID is empty, got %s", joinedNoRef)
	}
}

func TestWave38BuildDWSAttachmentArgsDMNoSilentRefSenderFallback(t *testing.T) {
	req := domain.DingTalkReplyRequest{
		TargetMode:  "dm",
		Target:      "李四",
		TargetID:    "",
		RefSenderID: "orig_uid",
		Quote:       false,
	}

	args, method, err := BuildDWSAttachmentArgs(req, "report.xlsx", false)
	if err == nil {
		t.Fatalf("expected explicit error instead of routing to orig_uid, got method=%s args=%v", method, args)
	}
	if !strings.Contains(err.Error(), "openDingTalkId") {
		t.Fatalf("expected missing openDingTalkId error, got %v", err)
	}

	// Even if TargetID mistakenly carries a group cid, DM must fail closed instead of substituting RefSenderID.
	reqBadID := req
	reqBadID.TargetID = "cidWrongGroup"
	if args2, method2, err2 := BuildDWSAttachmentArgs(reqBadID, "shot.png", true); err2 == nil {
		t.Fatalf("expected explicit error on cid TargetID in DM, got method=%s args=%v", method2, args2)
	}
}

func TestWave38BuildDWSAttachmentArgsAllowsRefFallbackWhenEmptyTargetOrQuote(t *testing.T) {
	// 1. Group fallback when Target == ""
	args, method, err := BuildDWSAttachmentArgs(domain.DingTalkReplyRequest{
		TargetMode: "group",
		Target:     "",
		TargetID:   "",
		RefConvID:  "cidOrig",
	}, "spec.pdf", false)
	if err != nil {
		t.Fatalf("group empty-target fallback failed: %v", err)
	}
	if joined := strings.Join(args, " "); method != "dws_group_file" || !strings.Contains(joined, "--group cidOrig") {
		t.Fatalf("expected --group cidOrig for empty Target, got method=%s args=%s", method, joined)
	}

	// 2. Group fallback when Quote == true && RefMsgID != ""
	args, method, err = BuildDWSAttachmentArgs(domain.DingTalkReplyRequest{
		TargetMode: "group",
		Target:     "研发群B",
		TargetID:   "",
		RefConvID:  "cidOrig",
		Quote:      true,
		RefMsgID:   "msg-quote-1",
	}, "shot.png", true)
	if err != nil {
		t.Fatalf("group quote fallback failed: %v", err)
	}
	if joined := strings.Join(args, " "); method != "dws_group_image" || !strings.Contains(joined, "--group cidOrig") {
		t.Fatalf("expected --group cidOrig when quoting RefMsgID, got method=%s args=%s", method, joined)
	}

	// 3. DM fallback when Target == ""
	args, method, err = BuildDWSAttachmentArgs(domain.DingTalkReplyRequest{
		TargetMode:  "dm",
		Target:      "",
		TargetID:    "",
		RefSenderID: "orig_uid",
	}, "report.xlsx", false)
	if err != nil {
		t.Fatalf("dm empty-target fallback failed: %v", err)
	}
	if joined := strings.Join(args, " "); method != "dws_dm_file" || !strings.Contains(joined, "--open-dingtalk-id orig_uid") {
		t.Fatalf("expected --open-dingtalk-id orig_uid for empty Target, got method=%s args=%s", method, joined)
	}

	// 4. DM fallback when Quote == true && RefMsgID != ""
	args, method, err = BuildDWSAttachmentArgs(domain.DingTalkReplyRequest{
		TargetMode:  "dm",
		Target:      "李四",
		TargetID:    "",
		RefSenderID: "orig_uid",
		Quote:       true,
		RefMsgID:    "msg-quote-2",
	}, "shot.png", true)
	if err != nil {
		t.Fatalf("dm quote fallback failed: %v", err)
	}
	if joined := strings.Join(args, " "); method != "dws_dm_image" || !strings.Contains(joined, "--open-dingtalk-id orig_uid") {
		t.Fatalf("expected --open-dingtalk-id orig_uid when quoting RefMsgID, got method=%s args=%s", method, joined)
	}
}

func TestWave38ResolveMissingDingTalkTargetIDPreventsSilentMisdirection(t *testing.T) {
	dtDirMu.Lock()
	origCache := dtDirCache
	dtDirCache = domain.DingTalkDirectory{
		Groups: []domain.DingTalkGroupOption{
			{ID: "cidCachedA", Name: "研发群A"},
		},
		People: []domain.DingTalkPersonOption{
			{OpenDingTalkID: "uid_zhangsan", Name: "张三", DisplayName: "张三"},
		},
	}
	dtDirMu.Unlock()
	t.Cleanup(func() {
		dtDirMu.Lock()
		dtDirCache = origCache
		dtDirMu.Unlock()
	})

	// Explicit group target not in cache: MUST keep TargetID empty instead of falling back to RefConvID.
	groupMiss := domain.DingTalkReplyRequest{
		TargetMode: "group",
		Target:     "研发群B",
		RefConvID:  "cidOrig",
	}
	resolveMissingDingTalkTargetID(&groupMiss)
	if groupMiss.TargetID != "" {
		t.Fatalf("expected empty TargetID for uncached explicit group target, got %q", groupMiss.TargetID)
	}

	// Explicit group target in cache: resolves to cached group ID.
	groupHit := domain.DingTalkReplyRequest{
		TargetMode: "group",
		Target:     "研发群A",
		RefConvID:  "cidOrig",
	}
	resolveMissingDingTalkTargetID(&groupHit)
	if groupHit.TargetID != "cidCachedA" {
		t.Fatalf("expected cached group ID cidCachedA, got %q", groupHit.TargetID)
	}

	// Group fallback allowed when Target == "" or Quote && RefMsgID != "".
	groupEmpty := domain.DingTalkReplyRequest{
		TargetMode: "group",
		Target:     "",
		RefConvID:  "cidOrig",
	}
	resolveMissingDingTalkTargetID(&groupEmpty)
	if groupEmpty.TargetID != "cidOrig" {
		t.Fatalf("expected cidOrig fallback when Target is empty, got %q", groupEmpty.TargetID)
	}

	groupQuote := domain.DingTalkReplyRequest{
		TargetMode: "group",
		Target:     "研发群B",
		RefConvID:  "cidOrig",
		Quote:      true,
		RefMsgID:   "msg-1",
	}
	resolveMissingDingTalkTargetID(&groupQuote)
	if groupQuote.TargetID != "cidOrig" {
		t.Fatalf("expected cidOrig fallback when quoting RefMsgID, got %q", groupQuote.TargetID)
	}

	// Explicit DM target not in cache: MUST keep TargetID empty instead of falling back to RefSenderID.
	dmMiss := domain.DingTalkReplyRequest{
		TargetMode:  "dm",
		Target:      "李四",
		RefSenderID: "orig_uid",
	}
	resolveMissingDingTalkTargetID(&dmMiss)
	if dmMiss.TargetID != "" {
		t.Fatalf("expected empty TargetID for uncached explicit DM target, got %q", dmMiss.TargetID)
	}

	// Explicit DM target in cache: resolves to cached openDingTalkId.
	dmHit := domain.DingTalkReplyRequest{
		TargetMode:  "dm",
		Target:      "张三",
		RefSenderID: "orig_uid",
	}
	resolveMissingDingTalkTargetID(&dmHit)
	if dmHit.TargetID != "uid_zhangsan" {
		t.Fatalf("expected cached openDingTalkId uid_zhangsan, got %q", dmHit.TargetID)
	}

	// DM fallback allowed when Target == "" or Quote && RefMsgID != "".
	dmEmpty := domain.DingTalkReplyRequest{
		TargetMode:  "dm",
		Target:      "",
		RefSenderID: "orig_uid",
	}
	resolveMissingDingTalkTargetID(&dmEmpty)
	if dmEmpty.TargetID != "orig_uid" {
		t.Fatalf("expected orig_uid fallback when Target is empty, got %q", dmEmpty.TargetID)
	}

	dmQuote := domain.DingTalkReplyRequest{
		TargetMode:  "dm",
		Target:      "李四",
		RefSenderID: "orig_uid",
		Quote:       true,
		RefMsgID:    "msg-2",
	}
	resolveMissingDingTalkTargetID(&dmQuote)
	if dmQuote.TargetID != "orig_uid" {
		t.Fatalf("expected orig_uid fallback when quoting RefMsgID, got %q", dmQuote.TargetID)
	}
}
