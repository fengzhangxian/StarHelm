package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"starhelm/internal/domain"
)

// YunxiaoDevOpsPayloads bundles raw JSON/text responses from Yunxiao Codeup & Flow MCP tools
// for deterministic parsing and unit testing without live network calls.
type YunxiaoDevOpsPayloads struct {
	OrgID            string
	RepoName         string
	Branch           string
	TaskExternal     string
	TaskSerial       string
	ExplicitMRID     string
	ExplicitMRURL    string
	ExplicitMRMerged bool
	MRListRaw        string
	MRDetailRaw      string
	PipelineRaw      string
	LatestRunRaw     string
	JobLogRaw        string
}

type devopsExplicitRefs struct {
	OrgID        string
	RepoFullPath string
	RepoLeaf     string
	MRID         string
	MRURL        string
	MRMergedHint bool
	PipelineID   string
	PipelineName string
	PipelineURL  string
}

var (
	devopsSerialRe        = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}-\d{1,7}\b`)
	devopsANSIRe          = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07]*\x07`)
	devopsCodeupMRURLRe   = regexp.MustCompile(`https?://codeup\.aliyun\.com/([A-Za-z0-9_-]+)/([A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+){0,3})/(?:change|merge_requests)/(\d+)`)
	devopsCodeupRepoURLRe = regexp.MustCompile(`https?://codeup\.aliyun\.com/([A-Za-z0-9_-]+)/([A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+){0,3})/(?:change|merge_requests|tree|blob|commit|commits)(?:/|\b)`)
	devopsFlowURLRe       = regexp.MustCompile(`https?://flow\.aliyun\.com/pipelines/(\d+)(?:/runs/(\d+))?`)
	devopsMRNumRe         = regexp.MustCompile(`(?i)\b(?:MR|合并请求)\s*#(\d{1,7})\b`)
	devopsPipeNamedIDRe   = regexp.MustCompile("(?i)(?:流水线|pipeline)\\s*[`「\"']?([A-Za-z0-9][A-Za-z0-9_.-]{2,80})[`」\"']?\\s*(?:[（(]\\s*(?:ID|pipelineId|pipeline_id)\\s*[:：=]?\\s*[`]?(\\d{4,12})[`]?|\\s+(?:ID|pipelineId|pipeline_id)\\s*[:：=]?\\s*[`]?(\\d{4,12})[`]?)")
	devopsPipeIDOnlyRe    = regexp.MustCompile("(?i)(?:pipelineId|pipeline_id|流水线\\s*ID)\\s*[:：=]?\\s*[`\"']?(\\d{4,12})[`\"']?")
	devopsPipeNameOnlyRe  = regexp.MustCompile("(?i)(?:流水线|pipeline)\\s*[`「\"']([A-Za-z0-9][A-Za-z0-9_.-]{3,80})[`」\"']")
	devopsRepoLabelRe     = regexp.MustCompile("(?i)(?:仓库|代码库|codeup\\s*仓库|repo(?:sitory)?)\\s*[:：=]?\\s*[`「\"']?([A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+){0,2})[`」\"']?")
	devopsBranchLabelRe   = regexp.MustCompile("(?i)(?:源?分支|sourceBranch|branch)\\s*[:：=]?\\s*[`「\"']?([A-Za-z0-9._-]+/[A-Za-z0-9._/-]{2,100})[`」\"']?")
	devopsBranchConvRe    = regexp.MustCompile("(?:^|[\\s`「\"'(（,;；])((?:fix|feat|feature|bugfix|hotfix|chore|refactor|perf|release|test)/[A-Za-z0-9._/-]{2,100})")
	devopsFileURLRe       = regexp.MustCompile(`file://(?:localhost)?(/(?:[A-Za-z]:/)?[^\s)）\]` + "`" + `"'<>#]+)`)
)

// ExtractDevOpsSerial returns the best-effort issue/ticket serial (e.g. WTFP-1461) from a task.
func ExtractDevOpsSerial(task domain.Task) string {
	return devopsExtractSerial(task)
}

// ExtractDevOpsBranchHint extracts an explicit feature branch name from task metadata or deliverable summary.
func ExtractDevOpsBranchHint(task domain.Task) string {
	return devopsExtractBranchHint(task)
}

// FetchYunxiaoDevOpsStatus queries Yunxiao Codeup (MR) and Flow (Pipeline & failure log tail)
// for a task, returning graceful partial results without ever panicking.
func FetchYunxiaoDevOpsStatus(ctx context.Context, cfg domain.AppSettings, task domain.Task) domain.DevOpsStatus {
	now := time.Now().UTC()
	refs := devopsExtractExplicitRefs(task)
	branch := strings.TrimSpace(task.BranchName)
	if branch == "" || devopsIsGenericBranch(branch) {
		if hinted := devopsExtractBranchHint(task); hinted != "" {
			branch = hinted
		}
	}
	hints := devopsRepoHints(task)
	primaryHint := ""
	if len(hints) > 0 {
		primaryHint = hints[0]
	}

	out := domain.DevOpsStatus{
		RepoName:  primaryHint,
		Branch:    branch,
		CheckedAt: now,
	}

	ep := resolveYunxiaoEndpoint(cfg)
	if strings.TrimSpace(ep) == "" {
		out.Error = "云效 MCP 地址未配置"
		return out
	}

	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 12*time.Second)

	orgID := strings.TrimSpace(task.SourceOrgID)
	if orgID == "" {
		orgID = strings.TrimSpace(refs.OrgID)
	}
	if orgID == "" {
		orgID = strings.TrimSpace(cfg.YunxiaoOrgID)
	}
	if orgID == "" {
		orgRaw, err := client.CallTool(ctx, "yunxiao__get_current_organization_info", map[string]any{})
		if err != nil {
			out.Error = fmt.Sprintf("云效组织识别失败: %v", err)
			return out
		}
		orgID = strings.TrimSpace(extractJSONField(orgRaw, "lastOrganization", "organizationId", "id"))
	}
	if orgID == "" {
		out.Error = "未获取到云效 organizationId"
		return out
	}

	var partialErrs []string

	// 1. Codeup repository & change request lookup
	repoID := ""
	repoName := primaryHint
	repoArgs := map[string]any{
		"organizationId": orgID,
		"perPage":        50,
	}
	if primaryHint != "" {
		repoArgs["search"] = primaryHint
	}
	reposRaw, repoErr := client.CallTool(ctx, "yunxiao__list_repositories", repoArgs)
	if repoErr == nil {
		repoID, repoName = devopsMatchRepository(reposRaw, hints)
		if repoID == "" && primaryHint != "" {
			if allRaw, err2 := client.CallTool(ctx, "yunxiao__list_repositories", map[string]any{
				"organizationId": orgID,
				"perPage":        50,
			}); err2 == nil {
				repoID, repoName = devopsMatchRepository(allRaw, hints)
			}
		}
	} else {
		partialErrs = append(partialErrs, fmt.Sprintf("Codeup 仓库查询失败: %v", repoErr))
	}
	if repoName == "" {
		if refs.RepoLeaf != "" {
			repoName = refs.RepoLeaf
		} else {
			repoName = primaryHint
		}
	}

	// Run Codeup MR lookup and Flow Pipeline lookup concurrently to halve wall-clock latency.
	taskSerial := devopsExtractSerial(task)
	var (
		mrRaw        string
		mrDetailRaw  string
		mrPartialErr string

		pipeID         = refs.PipelineID
		pipeName       = refs.PipelineName
		pipeURL        = refs.PipelineURL
		pipelinesRaw   string
		latestRunRaw   string
		jobLogRaw      string
		pipePartialErr []string
	)

	var wg sync.WaitGroup
	wg.Add(2)

	// Branch A: Codeup change request lookup
	go func() {
		defer wg.Done()
		mrArgs := map[string]any{
			"organizationId": orgID,
			"perPage":        30,
			"orderBy":        "updated_at",
			"sort":           "desc",
		}
		if repoID != "" {
			mrArgs["projectIds"] = repoID
		}
		raw, mrErr := client.CallTool(ctx, "yunxiao__list_change_requests", mrArgs)
		if mrErr != nil {
			mrPartialErr = fmt.Sprintf("Codeup MR 查询失败: %v", mrErr)
		} else {
			mrRaw = raw
		}

		if refs.MRID != "" {
			matchedID, _, _, _, _ := devopsMatchMR(mrRaw, branch, strings.TrimSpace(task.ExternalID), taskSerial, refs.MRID)
			if matchedID == "" {
				repoKey := repoID
				if repoKey == "" && refs.RepoFullPath != "" {
					repoKey = url.PathEscape(orgID + "/" + strings.TrimPrefix(refs.RepoFullPath, "/"))
				}
				if repoKey != "" {
					if rawOne, oneErr := client.CallTool(ctx, "yunxiao__get_change_request", map[string]any{
						"organizationId": orgID,
						"repositoryId":   repoKey,
						"localId":        refs.MRID,
					}); oneErr == nil && strings.TrimSpace(rawOne) != "" {
						mrDetailRaw = rawOne
					}
				}
			}
		}
	}()

	// Branch B: Flow pipeline list & latest run lookup
	go func() {
		defer wg.Done()
		pipeHints := make([]string, 0, len(hints)+2)
		if refs.PipelineName != "" {
			pipeHints = append(pipeHints, refs.PipelineName)
		}
		pipeHints = append(pipeHints, hints...)

		if pipeID == "" {
			pipeArgs := map[string]any{
				"organizationId": orgID,
				"perPage":        30,
			}
			if refs.PipelineName != "" {
				pipeArgs["pipelineName"] = refs.PipelineName
			} else if repoName != "" {
				pipeArgs["pipelineName"] = repoName
			} else if primaryHint != "" {
				pipeArgs["pipelineName"] = primaryHint
			}
			var pipeErr error
			pipelinesRaw, pipeErr = client.CallTool(ctx, "yunxiao__list_pipelines", pipeArgs)
			if pipeErr == nil {
				pipeID, pipeName, pipeURL, _ = devopsMatchPipeline(pipelinesRaw, branch, repoName, pipeHints)
				if pipeID == "" && pipeArgs["pipelineName"] != nil {
					if allPipesRaw, err2 := client.CallTool(ctx, "yunxiao__list_pipelines", map[string]any{
						"organizationId": orgID,
						"perPage":        30,
					}); err2 == nil {
						pipelinesRaw = allPipesRaw
						pipeID, pipeName, pipeURL, _ = devopsMatchPipeline(pipelinesRaw, branch, repoName, pipeHints)
					}
				}
			} else {
				pipePartialErr = append(pipePartialErr, fmt.Sprintf("Flow 流水线列表查询失败: %v", pipeErr))
			}
		}

		if pipeID != "" {
			runRaw, runErr := client.CallTool(ctx, "yunxiao__get_latest_pipeline_run", map[string]any{
				"organizationId": orgID,
				"pipelineId":     pipeID,
			})
			if runErr != nil {
				pipePartialErr = append(pipePartialErr, fmt.Sprintf("Flow 流水线运行状态查询失败: %v", runErr))
			} else {
				latestRunRaw = runRaw
				runPipeID, runID, _, runStatus, _, _, failedJobID := devopsParseLatestRun(latestRunRaw)
				if runPipeID == "" {
					runPipeID = pipeID
				}
				if runStatus == "fail" && runPipeID != "" && runID != "" && failedJobID != "" {
					if rawLog, logErr := client.CallTool(ctx, "yunxiao__get_pipeline_job_run_log", map[string]any{
						"organizationId": orgID,
						"pipelineId":     runPipeID,
						"pipelineRunId":  runID,
						"jobId":          failedJobID,
					}); logErr == nil {
						jobLogRaw = rawLog
					}
				}
			}
		}
	}()

	wg.Wait()
	if mrPartialErr != "" {
		partialErrs = append(partialErrs, mrPartialErr)
	}
	partialErrs = append(partialErrs, pipePartialErr...)

	parsed := ParseYunxiaoDevOpsPayloads(YunxiaoDevOpsPayloads{
		OrgID:            orgID,
		RepoName:         repoName,
		Branch:           branch,
		TaskExternal:     strings.TrimSpace(task.ExternalID),
		TaskSerial:       taskSerial,
		ExplicitMRID:     refs.MRID,
		ExplicitMRURL:    refs.MRURL,
		ExplicitMRMerged: refs.MRMergedHint,
		MRListRaw:        mrRaw,
		MRDetailRaw:      mrDetailRaw,
		PipelineRaw:      pipelinesRaw,
		LatestRunRaw:     latestRunRaw,
		JobLogRaw:        jobLogRaw,
	})
	if parsed.PipelineID == "" && pipeID != "" {
		parsed.PipelineID = pipeID
	}
	if parsed.PipelineName == "" && pipeName != "" {
		parsed.PipelineName = pipeName
	}
	if parsed.PipelineURL == "" && pipeURL != "" {
		parsed.PipelineURL = pipeURL
	}
	if parsed.DeployEnv == "" && parsed.PipelineName != "" {
		parsed.DeployEnv = devopsInferDeployEnv(parsed.PipelineName, parsed.Branch)
	}
	// Guard against false-positive pipeline attribution:
	// When the task has NO explicit pipeline reference (ID/name/URL) AND no matched MR yet,
	// a fuzzy-matched pipeline's latest run belongs to some earlier unrelated change — never display it as
	// "pipeline passed / deployed" for this task.
	hasExplicitPipeRef := strings.TrimSpace(refs.PipelineID) != "" || strings.TrimSpace(refs.PipelineName) != "" || strings.TrimSpace(refs.PipelineURL) != ""
	if !hasExplicitPipeRef && strings.TrimSpace(parsed.MRID) == "" && (parsed.MRStatus == "" || parsed.MRStatus == "none") {
		parsed.PipelineID = ""
		parsed.PipelineName = ""
		parsed.PipelineStatus = "none"
		parsed.PipelineURL = ""
		parsed.DeployEnv = ""
		parsed.FailureLogTail = ""
	}
	parsed.CheckedAt = time.Now().UTC()
	if len(partialErrs) > 0 {
		parsed.Error = strings.Join(partialErrs, "; ")
	}
	return parsed
}

// ParseYunxiaoDevOpsPayloads parses raw Yunxiao Codeup MR, Flow pipeline run, and job log payloads
// into a normalized DevOpsStatus for deterministic testing and live fetching.
func ParseYunxiaoDevOpsPayloads(p YunxiaoDevOpsPayloads) domain.DevOpsStatus {
	out := domain.DevOpsStatus{
		RepoName:       strings.TrimSpace(p.RepoName),
		Branch:         strings.TrimSpace(p.Branch),
		MRStatus:       "none",
		PipelineStatus: "none",
		CheckedAt:      time.Now().UTC(),
	}

	// Parse MR list (and optional single MR detail fallback)
	if strings.TrimSpace(p.MRListRaw) != "" {
		mrID, mrTitle, mrStatus, mrURL, mrBranch := devopsMatchMR(p.MRListRaw, p.Branch, p.TaskExternal, p.TaskSerial, p.ExplicitMRID)
		if mrID != "" || mrTitle != "" || mrStatus != "" {
			out.MRID = mrID
			out.MRTitle = mrTitle
			if mrStatus != "" {
				out.MRStatus = mrStatus
			}
			out.MRURL = mrURL
			if out.Branch == "" && mrBranch != "" {
				out.Branch = mrBranch
			}
		}
	}
	if out.MRID == "" && strings.TrimSpace(p.MRDetailRaw) != "" {
		mrID, mrTitle, mrStatus, mrURL, mrBranch := devopsParseSingleMR(p.MRDetailRaw)
		if mrID != "" || mrTitle != "" || mrStatus != "" {
			out.MRID = mrID
			out.MRTitle = mrTitle
			if mrStatus != "" {
				out.MRStatus = mrStatus
			}
			out.MRURL = mrURL
			if out.Branch == "" && mrBranch != "" {
				out.Branch = mrBranch
			}
		}
	}
	if out.MRID == "" && (strings.TrimSpace(p.ExplicitMRID) != "" || strings.TrimSpace(p.ExplicitMRURL) != "") {
		out.MRID = strings.TrimSpace(p.ExplicitMRID)
		out.MRURL = strings.TrimSpace(p.ExplicitMRURL)
		if p.ExplicitMRMerged {
			out.MRStatus = "merged"
		} else if out.MRURL != "" {
			out.MRStatus = "opened"
		}
	}
	if out.MRURL == "" && strings.TrimSpace(p.ExplicitMRURL) != "" {
		out.MRURL = strings.TrimSpace(p.ExplicitMRURL)
	}

	// Parse pipeline metadata from list (if provided)
	var hints []string
	if out.RepoName != "" {
		hints = append(hints, out.RepoName)
	}
	if strings.TrimSpace(p.PipelineRaw) != "" {
		pID, pName, pURL, pEnv := devopsMatchPipeline(p.PipelineRaw, p.Branch, out.RepoName, hints)
		out.PipelineID = pID
		out.PipelineName = pName
		out.PipelineURL = pURL
		out.DeployEnv = pEnv
	}

	// Parse latest pipeline run
	if strings.TrimSpace(p.LatestRunRaw) != "" {
		runPipeID, runID, runName, runStatus, runURL, runEnv, _ := devopsParseLatestRun(p.LatestRunRaw)
		if runPipeID != "" {
			out.PipelineID = runPipeID
		}
		if runName != "" {
			out.PipelineName = runName
		}
		if runStatus != "" {
			out.PipelineStatus = runStatus
		}
		if runURL != "" {
			out.PipelineURL = runURL
		} else if out.PipelineURL == "" && out.PipelineID != "" && runID != "" {
			out.PipelineURL = fmt.Sprintf("https://flow.aliyun.com/pipelines/%s/runs/%s", out.PipelineID, runID)
		}
		if runEnv != "" {
			out.DeployEnv = runEnv
		} else if out.DeployEnv == "" {
			out.DeployEnv = devopsInferDeployEnv(out.PipelineName, out.Branch)
		}
	}

	if out.PipelineStatus == "fail" && strings.TrimSpace(p.JobLogRaw) != "" {
		logText := devopsExtractLogText(p.JobLogRaw)
		out.FailureLogTail = devopsTrimLogTail(logText, 30)
	}

	return out
}

func devopsStripANSIAndTail(s string, maxBytes int) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if maxBytes > 0 && len(s) > maxBytes {
		s = s[len(s)-maxBytes:]
	}
	return devopsANSIRe.ReplaceAllString(s, "")
}

func devopsTaskCorpus(task domain.Task) []string {
	var parts []string
	for _, raw := range []string{task.Summary, task.LatestProgress, task.Description, devopsStripANSIAndTail(task.LiveScreen, 12000)} {
		if s := strings.TrimSpace(raw); s != "" {
			parts = append(parts, s)
		}
	}
	return parts
}

func devopsExtractExplicitRefs(task domain.Task) devopsExplicitRefs {
	var refs devopsExplicitRefs
	corpus := devopsTaskCorpus(task)
	for _, text := range corpus {
		if refs.MRURL == "" {
			if m := devopsCodeupMRURLRe.FindStringSubmatch(text); len(m) >= 4 {
				refs.MRURL = strings.TrimRight(m[0], ".,;:)]}>'\"`")
				refs.OrgID = strings.TrimSpace(m[1])
				refs.RepoFullPath = strings.Trim(strings.TrimSpace(m[2]), "/")
				if idx := strings.LastIndex(refs.RepoFullPath, "/"); idx >= 0 {
					refs.RepoLeaf = refs.RepoFullPath[idx+1:]
				} else {
					refs.RepoLeaf = refs.RepoFullPath
				}
				refs.MRID = strings.TrimSpace(m[3])
			}
		}
		if refs.RepoFullPath == "" {
			if m := devopsCodeupRepoURLRe.FindStringSubmatch(text); len(m) >= 3 {
				if refs.OrgID == "" {
					refs.OrgID = strings.TrimSpace(m[1])
				}
				refs.RepoFullPath = strings.Trim(strings.TrimSpace(m[2]), "/")
				if idx := strings.LastIndex(refs.RepoFullPath, "/"); idx >= 0 {
					refs.RepoLeaf = refs.RepoFullPath[idx+1:]
				} else {
					refs.RepoLeaf = refs.RepoFullPath
				}
			}
		}
		if refs.MRID == "" {
			if m := devopsMRNumRe.FindStringSubmatch(text); len(m) >= 2 {
				refs.MRID = strings.TrimSpace(m[1])
			}
		}
		if !refs.MRMergedHint {
			low := strings.ToLower(text)
			if (strings.Contains(low, "mr") || strings.Contains(text, "合并请求")) &&
				(strings.Contains(text, "已合并") || strings.Contains(text, "已合入") || strings.Contains(text, "合并至") || strings.Contains(text, "合入") || strings.Contains(low, "merged")) {
				refs.MRMergedHint = true
			}
		}
		if refs.PipelineID == "" {
			if m := devopsFlowURLRe.FindStringSubmatch(text); len(m) >= 2 {
				refs.PipelineID = strings.TrimSpace(m[1])
				refs.PipelineURL = strings.TrimRight(m[0], ".,;:)]}>'\"`")
			}
		}
		if refs.PipelineID == "" {
			if m := devopsPipeNamedIDRe.FindStringSubmatch(text); len(m) >= 4 {
				if refs.PipelineName == "" {
					refs.PipelineName = strings.TrimSpace(m[1])
				}
				if strings.TrimSpace(m[2]) != "" {
					refs.PipelineID = strings.TrimSpace(m[2])
				} else if strings.TrimSpace(m[3]) != "" {
					refs.PipelineID = strings.TrimSpace(m[3])
				}
			}
		}
		if refs.PipelineID == "" {
			if m := devopsPipeIDOnlyRe.FindStringSubmatch(text); len(m) >= 2 {
				refs.PipelineID = strings.TrimSpace(m[1])
			}
		}
		if refs.PipelineName == "" {
			if m := devopsPipeNameOnlyRe.FindStringSubmatch(text); len(m) >= 2 {
				refs.PipelineName = strings.TrimSpace(m[1])
			}
		}
	}
	return refs
}

func devopsExtractBranchHint(task domain.Task) string {
	if b := devopsNormalizeBranch(task.BranchName); b != "" && !devopsIsGenericBranch(b) {
		return b
	}
	isLikelyBranch := func(cand string) bool {
		c := devopsNormalizeBranch(strings.TrimRight(cand, ".,;:)]}>'\"`"))
		if c == "" || devopsIsGenericBranch(c) || !strings.Contains(c, "/") {
			return false
		}
		low := strings.ToLower(c)
		if strings.Contains(low, "://") {
			return false
		}
		for _, ext := range []string{".js", ".ts", ".tsx", ".jsx", ".go", ".java", ".py", ".md", ".json", ".yml", ".yaml", ".xml", ".html", ".css", ".png", ".jpg", ".sql", ".sh", ".ps1"} {
			if strings.HasSuffix(low, ext) {
				return false
			}
		}
		for _, prefix := range []string{"app/", "deploy/", "src/", "public/", "internal/", "cmd/", "pkg/", "docs/", "http/", "https/"} {
			if strings.HasPrefix(low, prefix) {
				return false
			}
		}
		return true
	}
	for _, text := range devopsTaskCorpus(task) {
		for _, m := range devopsBranchLabelRe.FindAllStringSubmatch(text, -1) {
			if len(m) >= 2 && isLikelyBranch(m[1]) {
				return devopsNormalizeBranch(strings.TrimRight(m[1], ".,;:)]}>'\"`"))
			}
		}
		for _, m := range devopsBranchConvRe.FindAllStringSubmatch(text, -1) {
			if len(m) >= 2 && isLikelyBranch(m[1]) {
				return devopsNormalizeBranch(strings.TrimRight(m[1], ".,;:)]}>'\"`"))
			}
		}
	}
	return ""
}

func devopsDirHasGit(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

func devopsExtractChildReposFromWorkspace(task domain.Task) []string {
	ws := strings.TrimSpace(task.WorkspacePath)
	if ws == "" {
		ws = strings.TrimSpace(task.RepoPath)
	}
	if ws == "" || devopsDirHasGit(ws) {
		return nil
	}
	absWS, err := filepath.Abs(ws)
	if err != nil {
		return nil
	}
	wsSlash := strings.ToLower(strings.TrimRight(filepath.ToSlash(filepath.Clean(absWS)), "/")) + "/"

	var out []string
	seen := map[string]bool{}
	addSeg := func(seg string) {
		seg = strings.TrimSpace(seg)
		if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, `/\`) {
			return
		}
		low := strings.ToLower(seg)
		if seen[low] {
			return
		}
		if devopsDirHasGit(filepath.Join(absWS, seg)) {
			seen[low] = true
			out = append(out, seg)
		}
	}

	for _, f := range task.Files {
		norm := strings.TrimLeft(strings.ReplaceAll(strings.TrimSpace(f.Path), "\\", "/"), "./")
		if idx := strings.IndexByte(norm, '/'); idx > 0 {
			addSeg(norm[:idx])
		}
	}
	for _, text := range devopsTaskCorpus(task) {
		for _, m := range devopsFileURLRe.FindAllStringSubmatch(text, -1) {
			if len(m) < 2 {
				continue
			}
			p := filepath.ToSlash(strings.TrimSpace(m[1]))
			if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
				p = p[1:]
			}
			if strings.HasPrefix(strings.ToLower(p), wsSlash) {
				rest := p[len(wsSlash):]
				if idx := strings.IndexByte(rest, '/'); idx > 0 {
					addSeg(rest[:idx])
				}
			}
		}
	}
	return out
}

func devopsRepoHints(task domain.Task) []string {
	var raw []string
	refs := devopsExtractExplicitRefs(task)
	if refs.RepoLeaf != "" {
		raw = append(raw, refs.RepoLeaf)
	}
	if refs.RepoFullPath != "" && refs.RepoFullPath != refs.RepoLeaf {
		raw = append(raw, refs.RepoFullPath)
	}
	// Explicit "仓库：xxx" mentions in task summary/progress
	for _, text := range devopsTaskCorpus(task) {
		for _, m := range devopsRepoLabelRe.FindAllStringSubmatch(text, -1) {
			if len(m) < 2 {
				continue
			}
			cand := strings.Trim(strings.TrimSpace(m[1]), "/")
			if cand == "" || strings.Contains(cand, "://") {
				continue
			}
			if idx := strings.LastIndex(cand, "/"); idx >= 0 {
				raw = append(raw, cand[idx+1:], cand)
			} else {
				raw = append(raw, cand)
			}
		}
	}
	// Child git repos referenced via Files or file:/// links under a multi-repo parent workspace
	childRepos := devopsExtractChildReposFromWorkspace(task)
	raw = append(raw, childRepos...)

	// Workspace root base name (high priority if itself a git repo, lower fallback if multi-repo parent)
	ws := strings.TrimSpace(task.RepoPath)
	if ws == "" {
		ws = strings.TrimSpace(task.WorkspacePath)
	}
	if ws != "" {
		base := filepath.Base(filepath.Clean(ws))
		if base != "" && base != "." && base != string(filepath.Separator) && base != "/" {
			raw = append(raw, base)
		}
	}
	if rl := strings.TrimSpace(task.RepoLabel); rl != "" {
		raw = append(raw, rl)
	}
	if sp := strings.TrimSpace(task.SourceProject); sp != "" {
		raw = append(raw, sp)
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, h := range raw {
		k := strings.ToLower(strings.TrimSpace(h))
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, strings.TrimSpace(h))
	}
	return out
}

func devopsMatchSerialInText(s string) string {
	for _, m := range devopsSerialRe.FindAllString(s, -1) {
		idx := strings.IndexByte(m, '-')
		if idx <= 0 {
			continue
		}
		prefix := strings.ToUpper(m[:idx])
		digits := m[idx+1:]
		switch prefix {
		case "UTF", "SHA", "MD", "HTTP", "HTTPS", "TLS", "SSL", "AES", "RSA", "ISO", "RFC", "ANSI", "ASCII", "BASE", "WIN", "MAC", "X86", "ARM", "API", "ERR", "SQL":
			continue
		}
		// Skip date-stamped internal ledger IDs like BFF-20261204-01
		if len(digits) == 8 && (strings.HasPrefix(digits, "20") || strings.HasPrefix(digits, "19")) {
			continue
		}
		return m
	}
	return ""
}

func devopsExtractSerial(task domain.Task) string {
	for _, f := range task.Fields {
		lbl := strings.ToLower(strings.TrimSpace(f.Key))
		if strings.Contains(lbl, "serial") || strings.Contains(lbl, "编号") || strings.Contains(lbl, "单号") {
			if v := strings.TrimSpace(f.Value); v != "" {
				return v
			}
		}
	}
	for _, s := range []string{task.ExternalID, task.Title, task.Description, task.BranchName, task.Summary, task.LatestProgress} {
		if m := devopsMatchSerialInText(s); m != "" {
			return m
		}
	}
	return ""
}

func devopsMatchRepository(raw string, hints []string) (repoID, repoName string) {
	objs := decodeJSONObjects(raw, "repositories", "result", "items", "data")
	if len(objs) == 0 {
		return "", ""
	}
	bestScore := -1
	for _, m := range objs {
		id := devopsMapStr(m, "id", "projectId", "repositoryId")
		name := devopsMapStr(m, "name", "path")
		fullPath := devopsMapStr(m, "pathWithNamespace", "path_with_namespace", "nameWithNamespace", "name_with_namespace")
		if id == "" && name == "" {
			continue
		}
		score := 0
		lowName := strings.ToLower(name)
		lowFull := strings.ToLower(fullPath)
		for idx, h := range hints {
			lh := strings.ToLower(strings.TrimSpace(h))
			if lh == "" {
				continue
			}
			weight := 100 - idx*10
			if lowName == lh || strings.HasSuffix(lowFull, "/"+lh) {
				if weight+50 > score {
					score = weight + 50
				}
			} else if strings.Contains(lowName, lh) || strings.Contains(lowFull, lh) || (lowName != "" && strings.Contains(lh, lowName)) {
				if weight > score {
					score = weight
				}
			}
		}
		if score > bestScore {
			bestScore = score
			repoID = id
			if name != "" {
				repoName = name
			} else {
				repoName = fullPath
			}
		}
	}
	if bestScore <= 0 && len(hints) > 0 {
		return "", ""
	}
	return repoID, repoName
}

func devopsParseSingleMR(raw string) (mrID, mrTitle, mrStatus, mrURL, mrBranch string) {
	objs := decodeJSONObjects(raw, "changeRequest", "result", "data")
	if len(objs) == 0 {
		return "", "", "", "", ""
	}
	m := objs[0]
	if inner, ok := m["changeRequest"].(map[string]any); ok && len(inner) > 0 {
		m = inner
	} else if inner, ok := m["data"].(map[string]any); ok && len(inner) > 0 {
		m = inner
	}
	mrID = devopsMapStr(m, "localId", "local_id", "iid", "id", "mrId")
	mrTitle = devopsMapStr(m, "title", "subject")
	mrStatus = devopsNormalizeMRState(devopsMapStr(m, "status", "state"))
	mrURL = devopsMapStr(m, "webUrl", "web_url", "detailUrl", "detail_url", "url")
	mrBranch = devopsNormalizeBranch(devopsMapStr(m, "sourceBranch", "source_branch", "sourceBranchName", "branch"))
	return mrID, mrTitle, mrStatus, mrURL, mrBranch
}

func devopsMatchMR(raw, branch, taskExternal, taskSerial, explicitMRID string) (mrID, mrTitle, mrStatus, mrURL, mrBranch string) {
	objs := decodeJSONObjects(raw, "changeRequests", "result", "items", "data")
	if len(objs) == 0 {
		return "", "", "", "", ""
	}
	normBranch := devopsNormalizeBranch(branch)
	extLow := strings.ToLower(strings.TrimSpace(taskExternal))
	serialLow := strings.ToLower(strings.TrimSpace(taskSerial))
	expID := strings.TrimSpace(explicitMRID)

	bestTier := -1
	bestStateRank := -1

	for _, m := range objs {
		srcBranch := devopsNormalizeBranch(devopsMapStr(m, "sourceBranch", "source_branch", "sourceBranchName", "branch"))
		title := devopsMapStr(m, "title", "subject")
		desc := devopsMapStr(m, "description", "desc")
		id := devopsMapStr(m, "localId", "local_id", "iid", "id", "mrId")
		status := devopsNormalizeMRState(devopsMapStr(m, "status", "state"))
		urlStr := devopsMapStr(m, "webUrl", "web_url", "detailUrl", "detail_url", "url")

		tier := 0
		if expID != "" && id != "" && strings.EqualFold(id, expID) {
			tier = 4
		} else if normBranch != "" && srcBranch != "" && strings.EqualFold(srcBranch, normBranch) {
			tier = 3
		} else if normBranch != "" && srcBranch != "" &&
			!devopsIsGenericBranch(normBranch) &&
			(strings.Contains(strings.ToLower(srcBranch), strings.ToLower(normBranch)) ||
				strings.Contains(strings.ToLower(normBranch), strings.ToLower(srcBranch))) {
			tier = 2
		} else {
			haystack := strings.ToLower(title + "\n" + desc + "\n" + srcBranch)
			if serialLow != "" && strings.Contains(haystack, serialLow) {
				tier = 2
			} else if extLow != "" && len(extLow) >= 4 && strings.Contains(haystack, extLow) {
				tier = 1
			}
		}

		if tier == 0 {
			continue
		}
		stateRank := devopsMRStateRank(status)
		if tier > bestTier || (tier == bestTier && stateRank > bestStateRank) {
			bestTier = tier
			bestStateRank = stateRank
			mrID = id
			mrTitle = title
			mrStatus = status
			mrURL = urlStr
			mrBranch = srcBranch
		}
	}
	return mrID, mrTitle, mrStatus, mrURL, mrBranch
}

func devopsHintTokens(h string) []string {
	parts := strings.FieldsFunc(strings.ToLower(strings.TrimSpace(h)), func(r rune) bool {
		return r == '-' || r == '_' || r == '/' || r == '.' || r == ' '
	})
	var out []string
	for _, p := range parts {
		if len(p) >= 2 {
			out = append(out, p)
		}
	}
	return out
}

func devopsMatchPipeline(raw, branch, repoName string, hints []string) (pipelineID, pipelineName, pipelineURL, deployEnv string) {
	objs := decodeJSONObjects(raw, "pipelines", "result", "items", "data")
	if len(objs) == 0 {
		return "", "", "", ""
	}
	allHints := make([]string, 0, len(hints)+1)
	if strings.TrimSpace(repoName) != "" {
		allHints = append(allHints, strings.TrimSpace(repoName))
	}
	allHints = append(allHints, hints...)
	normBranch := strings.ToLower(devopsNormalizeBranch(branch))
	explicitProdHint := devopsInferDeployEnv(branch) == "prod"
	if !explicitProdHint {
		for _, h := range allHints {
			if devopsInferDeployEnv(h) == "prod" {
				explicitProdHint = true
				break
			}
		}
	}

	bestScore := -1
	for _, m := range objs {
		id := devopsMapStr(m, "id", "pipelineId", "pipeline_id")
		name := devopsMapStr(m, "name", "pipelineName", "pipeline_name")
		urlStr := devopsMapStr(m, "url", "webUrl", "detailUrl")
		env := devopsMapStr(m, "deployEnv", "env", "environment", "envName")
		if id == "" && name == "" {
			continue
		}
		lowName := strings.ToLower(name)
		candEnv := strings.TrimSpace(env)
		if candEnv == "" {
			candEnv = devopsInferDeployEnv(name, branch)
		}
		// Never fuzzy-match a production release pipeline unless the caller explicitly referenced a prod pipeline/branch.
		exactHintMatch := false
		for _, h := range allHints {
			if strings.EqualFold(strings.TrimSpace(h), strings.TrimSpace(name)) {
				exactHintMatch = true
				break
			}
		}
		if strings.EqualFold(candEnv, "prod") && !explicitProdHint && !exactHintMatch {
			continue
		}
		score := 0
		for idx, h := range allHints {
			lh := strings.ToLower(strings.TrimSpace(h))
			if lh == "" {
				continue
			}
			weight := 100 - idx*10
			if weight < 20 {
				weight = 20
			}
			if lowName == lh {
				if weight+50 > score {
					score = weight + 50
				}
			} else if strings.Contains(lowName, lh) {
				if weight+20 > score {
					score = weight + 20
				}
			} else if toks := devopsHintTokens(lh); len(toks) >= 2 {
				matched := 0
				for _, tk := range toks {
					if strings.Contains(lowName, tk) {
						matched++
					}
				}
				if matched == len(toks) && weight+15 > score {
					score = weight + 15
				}
			}
		}
		if score > 0 {
			if normBranch != "" && !devopsIsGenericBranch(normBranch) && strings.Contains(lowName, normBranch) {
				score += 30
			}
			if !explicitProdHint {
				switch strings.ToLower(candEnv) {
				case "test", "dev":
					score += 12
				case "pre", "staging":
					score += 6
				}
			}
		}
		if score > bestScore {
			bestScore = score
			pipelineID = id
			pipelineName = name
			pipelineURL = urlStr
			deployEnv = candEnv
		}
	}
	if bestScore <= 0 && len(allHints) > 0 {
		return "", "", "", ""
	}
	return pipelineID, pipelineName, pipelineURL, deployEnv
}

func devopsParseLatestRun(raw string) (pipelineID, runID, pipelineName, pipelineStatus, pipelineURL, deployEnv, failedJobID string) {
	objs := decodeJSONObjects(raw, "pipelineRun", "result", "data")
	if len(objs) == 0 {
		return "", "", "", "", "", "", ""
	}
	m := objs[0]
	// Handle nested pipelineRun inside a single wrapper object
	if inner, ok := m["pipelineRun"].(map[string]any); ok && len(inner) > 0 {
		m = inner
	} else if inner, ok := m["data"].(map[string]any); ok && len(inner) > 0 {
		m = inner
	}

	pipelineID = devopsMapStr(m, "pipelineId", "pipeline_id")
	runID = devopsMapStr(m, "pipelineRunId", "pipeline_run_id", "runId", "id")
	pipelineName = devopsMapStr(m, "pipelineName", "name")
	pipelineStatus = devopsNormalizePipelineStatus(devopsMapStr(m, "status", "state"))
	pipelineURL = devopsMapStr(m, "url", "webUrl", "detailUrl", "pipelineRunUrl")
	deployEnv = devopsMapStr(m, "deployEnv", "env", "environment", "envName")
	failedJobID = devopsMapStr(m, "failedJobId", "failed_job_id")

	var stageTexts []string
	if pipelineName != "" {
		stageTexts = append(stageTexts, pipelineName)
	}

	inspectJob := func(jm map[string]any) {
		jName := devopsMapStr(jm, "name", "jobName")
		if jName != "" {
			stageTexts = append(stageTexts, jName)
		}
		jStatus := devopsNormalizePipelineStatus(devopsMapStr(jm, "status", "state"))
		if failedJobID == "" && jStatus == "fail" {
			failedJobID = devopsMapStr(jm, "id", "jobId", "job_id")
		}
	}

	if stages, ok := m["stages"].([]any); ok {
		for _, stAny := range stages {
			sm, ok := stAny.(map[string]any)
			if !ok {
				continue
			}
			if sName := devopsMapStr(sm, "name", "stageName"); sName != "" {
				stageTexts = append(stageTexts, sName)
			}
			if si, ok := sm["stageInfo"].(map[string]any); ok {
				if sName := devopsMapStr(si, "name"); sName != "" {
					stageTexts = append(stageTexts, sName)
				}
				if jobs, ok := si["jobs"].([]any); ok {
					for _, jAny := range jobs {
						if jm, ok := jAny.(map[string]any); ok {
							inspectJob(jm)
						}
					}
				}
			}
			if jobs, ok := sm["jobs"].([]any); ok {
				for _, jAny := range jobs {
					if jm, ok := jAny.(map[string]any); ok {
						inspectJob(jm)
					}
				}
			}
		}
	}
	if jobs, ok := m["jobs"].([]any); ok {
		for _, jAny := range jobs {
			if jm, ok := jAny.(map[string]any); ok {
				inspectJob(jm)
			}
		}
	}

	if deployEnv == "" {
		deployEnv = devopsInferDeployEnv(stageTexts...)
	}
	return pipelineID, runID, pipelineName, pipelineStatus, pipelineURL, deployEnv, failedJobID
}

func devopsNormalizeBranch(b string) string {
	s := strings.TrimSpace(b)
	s = strings.TrimPrefix(s, "refs/heads/")
	s = strings.TrimPrefix(s, "origin/")
	return strings.TrimSpace(s)
}

func devopsIsGenericBranch(b string) bool {
	switch strings.ToLower(strings.TrimSpace(b)) {
	case "", "main", "master", "dev", "develop", "development", "test", "staging", "release", "head":
		return true
	}
	return false
}

func devopsNormalizeMRState(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "OPENED", "OPEN", "REOPENED", "UNDER_DEV", "UNDER_REVIEW", "TO_BE_MERGED":
		return "opened"
	case "MERGED", "ACCEPTED":
		return "merged"
	case "CLOSED", "DECLINED", "CANCELED", "CANCELLED":
		return "closed"
	default:
		return ""
	}
}

func devopsMRStateRank(st string) int {
	switch st {
	case "opened":
		return 3
	case "merged":
		return 2
	case "closed":
		return 1
	default:
		return 0
	}
}

func devopsNormalizePipelineStatus(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "RUNNING", "WAITING", "QUEUED", "PENDING", "IN_PROGRESS", "INIT":
		return "running"
	case "SUCCESS", "SUCCEEDED", "PASSED", "OK":
		return "success"
	case "FAIL", "FAILED", "ERROR", "TIMEOUT":
		return "fail"
	case "CANCELED", "CANCELLED", "ABORTED", "STOPPED":
		return "canceled"
	default:
		return ""
	}
}

func devopsInferDeployEnv(texts ...string) string {
	joined := strings.ToLower(strings.Join(texts, " "))
	switch {
	case strings.Contains(joined, "prod") || strings.Contains(joined, "生产") || strings.Contains(joined, "线上"):
		return "prod"
	case strings.Contains(joined, "pre") || strings.Contains(joined, "灰度") || strings.Contains(joined, "预发"):
		return "pre"
	case strings.Contains(joined, "staging") || strings.Contains(joined, "stage") || strings.Contains(joined, "uat"):
		return "staging"
	case strings.Contains(joined, "test") || strings.Contains(joined, "测试") || strings.Contains(joined, "sit"):
		return "test"
	case strings.Contains(joined, "dev") || strings.Contains(joined, "开发"):
		return "dev"
	default:
		return ""
	}
}

func devopsExtractLogText(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(s), &obj); err == nil && obj != nil {
			for _, k := range []string{"content", "log", "logs", "text", "message"} {
				if v, ok := obj[k].(string); ok && strings.TrimSpace(v) != "" {
					return v
				}
			}
			if dataMap, ok := obj["data"].(map[string]any); ok {
				for _, k := range []string{"content", "log", "logs", "text"} {
					if v, ok := dataMap[k].(string); ok && strings.TrimSpace(v) != "" {
						return v
					}
				}
			}
		}
	}
	return raw
}

func devopsTrimLogTail(raw string, maxLines int) string {
	if maxLines <= 0 {
		maxLines = 30
	}
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	norm = strings.TrimRight(norm, "\n")
	if strings.TrimSpace(norm) == "" {
		return ""
	}
	lines := strings.Split(norm, "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}

func devopsMapStr(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s := devopsAnyStr(v); s != "" {
				return s
			}
		}
	}
	return ""
}

func devopsAnyStr(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case json.Number:
		return strings.TrimSpace(x.String())
	default:
		return ""
	}
}

// FetchYunxiaoCollabCandidates discovers colleague-authored merged Codeup MRs and post-test/ready-to-release
// Projex work items across the organization without binding to any team-specific branch or status names.
func FetchYunxiaoCollabCandidates(ctx context.Context, cfg domain.AppSettings, sinceDays int) ([]domain.ReleaseCollabCandidate, []string) {
	ep := resolveYunxiaoEndpoint(cfg)
	if strings.TrimSpace(ep) == "" {
		return nil, nil
	}
	if sinceDays <= 0 || sinceDays > 60 {
		sinceDays = 14
	}
	scanCtx, cancel := context.WithTimeout(ctx, 16*time.Second)
	defer cancel()

	client := newYunxiaoMCPClient(ep, cfg.YunxiaoToken, 12*time.Second)
	orgID := strings.TrimSpace(cfg.YunxiaoOrgID)
	if orgID == "" {
		orgRaw, err := client.CallTool(scanCtx, "yunxiao__get_current_organization_info", map[string]any{})
		if err != nil {
			return nil, []string{"云效组织查询失败：" + err.Error()}
		}
		orgID = strings.TrimSpace(extractJSONField(orgRaw, "lastOrganization", "organizationId", "id"))
	}
	if orgID == "" {
		return nil, nil
	}

	// Identify current user dynamically so we can tag colleague-authored items without hardcoding names.
	selfNames := map[string]bool{}
	var initWarnings []string
	if uRaw, err := client.CallTool(scanCtx, "yunxiao__get_current_user", map[string]any{}); err == nil && strings.TrimSpace(uRaw) != "" {
		userObjs := decodeJSONObjects(uRaw, "data", "user", "result")
		// Also unwrap single nested object payloads like {"data":{...}} or {"user":{...}}
		var expanded []map[string]any
		for _, obj := range userObjs {
			expanded = append(expanded, obj)
			for _, wrapKey := range []string{"data", "user", "result"} {
				if sub, ok := obj[wrapKey].(map[string]any); ok && sub != nil {
					expanded = append(expanded, sub)
				}
			}
		}
		for _, obj := range expanded {
			for _, k := range []string{"name", "displayName", "nickName", "nickname", "realName", "username", "userName", "login", "id", "userId", "email"} {
				if v := strings.ToLower(strings.TrimSpace(devopsMapStr(obj, k))); v != "" {
					selfNames[v] = true
				}
			}
		}
	}
	selfKnown := len(selfNames) > 0
	if !selfKnown {
		initWarnings = append(initWarnings, "未能识别当前云效用户身份，云效协同项暂不自动归类为同事变更")
	}
	isSelfPerson := func(vals ...string) bool {
		for _, v := range vals {
			low := strings.ToLower(strings.TrimSpace(v))
			if low != "" && selfNames[low] {
				return true
			}
		}
		return false
	}

	cutoff := time.Now().UTC().AddDate(0, 0, -sinceDays)
	sinceDay := cutoff.Format("2006-01-02")

	var (
		mu       sync.Mutex
		out      []domain.ReleaseCollabCandidate
		warnings = append([]string(nil), initWarnings...)
		wg       sync.WaitGroup
	)
	wg.Add(2)

	// 1. Codeup recently merged MRs across accessible repos
	go func() {
		defer wg.Done()
		raw, err := client.CallTool(scanCtx, "yunxiao__list_change_requests", map[string]any{
			"organizationId": orgID,
			"state":          "merged",
			"perPage":        40,
			"orderBy":        "updated_at",
			"sort":           "desc",
		})
		if err != nil {
			mu.Lock()
			warnings = append(warnings, "云效 Codeup 已合并 MR 扫描失败："+err.Error())
			mu.Unlock()
			return
		}
		objs := decodeJSONObjects(raw, "changeRequests", "items", "data", "result")
		var local []domain.ReleaseCollabCandidate
		for _, obj := range objs {
			st := devopsNormalizeMRState(devopsMapStr(obj, "status", "state"))
			if st != "merged" {
				continue
			}
			updatedAt := parseYunxiaoFlexibleTime(devopsMapStr(obj, "updatedAt", "updated_at", "mergedAt", "merged_at", "createdAt"))
			if !updatedAt.IsZero() && updatedAt.Before(cutoff) {
				continue
			}
			if updatedAt.IsZero() {
				updatedAt = time.Now().UTC()
			}
			mrID := strings.TrimPrefix(devopsMapStr(obj, "localId", "local_id", "iid", "id"), "#")
			title := devopsMapStr(obj, "title", "subject")
			if title == "" {
				continue
			}
			mrURL := devopsMapStr(obj, "webUrl", "web_url", "detailUrl", "url")
			targetBranch := devopsMapStr(obj, "targetBranch", "target_branch")
			sourceBranch := devopsMapStr(obj, "sourceBranch", "source_branch")
			var commits []string
			seenSHA := map[string]bool{}
			for _, k := range []string{"mergeCommitSha", "merge_commit_sha", "lastCommitId", "headCommitId"} {
				sha := devopsMapStr(obj, k)
				if len(sha) > 8 {
					sha = sha[:8]
				}
				if sha != "" && !seenSHA[strings.ToLower(sha)] {
					seenSHA[strings.ToLower(sha)] = true
					commits = append(commits, sha)
				}
			}
			primarySHA := ""
			if len(commits) > 0 {
				primarySHA = commits[0]
			}
			repoName := devopsMapStr(obj, "projectName", "repositoryName", "repoName")
			if repoName == "" && mrURL != "" {
				if u, uErr := url.Parse(mrURL); uErr == nil {
					segs := strings.Split(strings.Trim(u.Path, "/"), "/")
					for i, seg := range segs {
						if (seg == "change" || seg == "merge_requests") && i > 0 {
							repoName = segs[i-1]
							break
						}
					}
				}
			}
			author := extractPersonName(obj["author"])
			if author == "" {
				author = devopsMapStr(obj, "authorName", "creatorName", "creator")
			}
			var authorIdentities []string
			authorIdentities = append(authorIdentities, author)
			if am, ok := obj["author"].(map[string]any); ok {
				for _, ak := range []string{"id", "userId", "username", "userName", "login", "email", "name", "displayName", "nickName"} {
					if v := devopsMapStr(am, ak); v != "" {
						authorIdentities = append(authorIdentities, v)
					}
				}
			}
			isColleague := selfKnown && author != "" && !isSelfPerson(authorIdentities...)
			reason := fmt.Sprintf("已合并至 %s 分支", fallbackStr(targetBranch, "默认"))
			if mrID != "" && sourceBranch != "" && targetBranch != "" {
				reason = fmt.Sprintf("MR #%s（%s → %s）已合并", mrID, sourceBranch, targetBranch)
			} else if sourceBranch != "" && targetBranch != "" {
				reason = fmt.Sprintf("（%s → %s）已合并", sourceBranch, targetBranch)
			}
			candKey := fallbackStr(mrID, primarySHA)
			if candKey == "" {
				candKey = title
			}
			local = append(local, domain.ReleaseCollabCandidate{
				ID:          fmt.Sprintf("yx_mr:%s:%s", strings.ToLower(fallbackStr(repoName, "repo")), candKey),
				Source:      "yunxiao_mr",
				SourceLabel: "云效已合并 MR",
				Contributor: author,
				Title:       title,
				Summary:     devopsMapStr(obj, "description"),
				ExternalID:  func() string { if mrID != "" { return "MR #" + mrID }; return "" }(),
				SourceURL:   mrURL,
				RepoName:    repoName,
				Branch:      targetBranch,
				MRID:        mrID,
				MRURL:       mrURL,
				Commits:     commits,
				DetectedAt:  updatedAt,
				Reason:      reason,
				IsColleague: isColleague,
			})
		}
		if len(local) > 0 {
			mu.Lock()
			out = append(out, local...)
			mu.Unlock()
		}
	}()

	// 2. Projex team work items in dynamically recognized post-test / ready-to-release statuses (concurrent per project)
	go func() {
		defer wg.Done()
		projRaw, err := client.CallTool(scanCtx, "yunxiao__search_projects", map[string]any{
			"organizationId": orgID,
			"perPage":        30,
		})
		if err != nil {
			mu.Lock()
			warnings = append(warnings, "云效项目列表查询失败："+err.Error())
			mu.Unlock()
			return
		}
		projects := parseYunxiaoProjects(projRaw)
		if len(cfg.IncludedYXProjects) > 0 {
			allow := toTrimmedSet(cfg.IncludedYXProjects)
			var filtered []yxProject
			for _, p := range projects {
				if allow[p.ID] || allow[p.Name] {
					filtered = append(filtered, p)
				}
			}
			projects = filtered
		}
		if len(projects) > 8 {
			totalProjs := len(projects)
			projects = projects[:8]
			mu.Lock()
			warnings = append(warnings, fmt.Sprintf("云效项目共 %d 个，为保证扫描速度仅扫描前 8 个（可在设置中指定关注项目）", totalProjs))
			mu.Unlock()
		}
		var (
			pwg sync.WaitGroup
			sem = make(chan struct{}, 4)
		)
		for _, proj := range projects {
			pwg.Add(1)
			go func(p yxProject) {
				defer pwg.Done()
				if scanCtx.Err() != nil {
					return
				}
				sem <- struct{}{}
				defer func() { <-sem }()
				if scanCtx.Err() != nil {
					return
				}
				raw, wErr := client.CallTool(scanCtx, "yunxiao__search_workitems", map[string]any{
					"organizationId": orgID,
					"spaceId":        p.ID,
					"spaceType":      "Project",
					"category":       "Req,Task,Bug",
					"perPage":        50,
					"orderBy":        "gmtModified",
					"sort":           "desc",
					"updatedAfter":   sinceDay,
				})
				if wErr != nil {
					if scanCtx.Err() == nil {
						mu.Lock()
						warnings = append(warnings, fmt.Sprintf("云效项目「%s」工单扫描失败：%v", p.Name, wErr))
						mu.Unlock()
					}
					return
				}
				rawObjs := decodeJSONObjects(raw, "workitems", "items", "data", "result")
				rawTimeByID := map[string]time.Time{}
				for _, ro := range rawObjs {
					id := devopsMapStr(ro, "id", "identifier", "workitemId")
					if id == "" {
						continue
					}
					if ts := parseYunxiaoFlexibleTime(devopsMapStr(ro, "gmtModified", "updatedAt", "updateTime", "gmtCreate", "createdAt")); !ts.IsZero() {
						rawTimeByID[id] = ts
					}
				}
				items := parseYunxiaoWorkitems(raw)
				var local []domain.ReleaseCollabCandidate
				for _, it := range items {
					if !isReleaseReadyWorkflowStatus(it.StatusName) {
						continue
					}
					assignee := strings.TrimSpace(it.Assignee)
					if assignee == "" {
						continue
					}
					if isSelfPerson(assignee, it.AssigneeID) {
						continue
					}
					extID := strings.TrimSpace(it.SerialNumber)
					ts := rawTimeByID[it.ID]
					if ts.IsZero() {
						ts = parseYunxiaoFlexibleTime(it.CreatedAt)
					}
					if !ts.IsZero() && ts.Before(cutoff) {
						continue
					}
					if ts.IsZero() {
						ts = time.Now().UTC()
					}
					wiURL := ""
					if p.ID != "" && it.ID != "" {
						wiURL = fmt.Sprintf("https://devops.aliyun.com/projex/project/%s/workitem/%s", p.ID, it.ID)
					}
					local = append(local, domain.ReleaseCollabCandidate{
						ID:          "yx_wi:" + fallbackStr(it.ID, extID),
						Source:      "yunxiao_workitem",
						SourceLabel: "云效已验收待发",
						Contributor: assignee,
						Title:       strings.TrimSpace(it.Subject),
						Summary:     cleanRichDescription(it.Description),
						ExternalID:  extID,
						SourceURL:   wiURL,
						DetectedAt:  ts,
						Reason:      fmt.Sprintf("项目「%s」状态已进入「%s」", p.Name, strings.TrimSpace(it.StatusName)),
						IsColleague: selfKnown,
					})
				}
				if len(local) > 0 {
					mu.Lock()
					out = append(out, local...)
					mu.Unlock()
				}
			}(proj)
		}
		pwg.Wait()
	}()

	wg.Wait()
	return out, warnings
}

var releaseReadyEnglishPosRe = regexp.MustCompile(`\b(?:qa\s*pass(?:ed)?|test\s*(?:pass(?:ed)?|done|complete(?:d)?)|verified|approved|staging|to\s+(?:be\s+)?release[d]?|ready\s+for\s+(?:prod|production|release|deploy))\b`)

// isReleaseReadyWorkflowStatus dynamically recognizes universal post-test / accepted / ready-to-release
// workflow state names across teams without hardcoding a single team's exact status label.
func isReleaseReadyWorkflowStatus(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	if s == "" {
		return false
	}
	for _, neg := range []string{
		"待验收", "验收中", "验收不通过", "验收驳回", "验收失败", "不通过", "驳回", "打回", "失败",
		"测试中", "预发测试中", "待测试", "待提测", "待处理", "待开发", "开发中", "进行中", "需求", "设计", "评审",
		"已发布", "已上线", "已关闭", "已取消", "已拒绝", "作废", "不处理", "重复", "重新打开",
		"unverified", "unapproved", "not ready", "ready for dev", "ready for qa", "ready for test",
		"fail", "reject", "cancel", "reopen", "block", "in progress", "todo", "closed", "deployed",
	} {
		if strings.Contains(s, neg) {
			return false
		}
	}
	for _, pos := range []string{
		"测试通过", "测试已完成", "测试完成", "测完", "验收通过", "验收已完成", "验收完成", "已验收",
		"待发布", "待上线", "可发布", "可上线", "准发布", "预发通过", "已预发", "预发环境",
	} {
		if strings.Contains(s, pos) {
			return true
		}
	}
	if releaseReadyEnglishPosRe.MatchString(s) {
		return true
	}
	for _, genNeg := range []string{"已完成", "done", "released", "open", "pending"} {
		if strings.Contains(s, genNeg) {
			return false
		}
	}
	return false
}

func parseYunxiaoFlexibleTime(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	if ms, err := strconv.ParseInt(s, 10, 64); err == nil && ms > 1_000_000_000 {
		if ms > 1_000_000_000_000 {
			return time.UnixMilli(ms).UTC()
		}
		return time.Unix(ms, 0).UTC()
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05.000-0700",
		"2006-01-02T15:04:05-0700",
		"2006-01-02T15:04:05+08:00",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}
