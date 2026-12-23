package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/Thanhbinh1905/greenhouse/internal/repository"
)

type ResolutionResponse struct {
	Finding   string `json:"finding"`
	Response  string `json:"response"`
	Reason    string `json:"reason"`
	Authority string `json:"authority,omitempty"`
}

type ResolutionCheck struct {
	Finding string `json:"finding"`
	Check   string `json:"check"`
	Kind    string `json:"kind,omitempty"`
	Reason  string `json:"reason"`
	File    string `json:"file,omitempty"`
	Start   int    `json:"start,omitempty"`
	End     int    `json:"end,omitempty"`
	// Unanswered marks a finding listed as open only because nobody answered.
	Unanswered bool `json:"unanswered,omitempty"`
	// Unread marks an answer from a round that left the finding's file unread.
	Unread bool `json:"unread,omitempty"`
	// Reported marks an open answer that comes from the round reporting the finding again.
	Reported bool `json:"reported,omitempty"`
}

type DeferralAuthority struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Choice string `json:"choice"`
	Actor  string `json:"actor"`
	Reason string `json:"reason"`
}

const responseContract = `Finish with only a JSON object {"responses":[{"finding":"selected finding id","response":"fixed|disputed|deferred","reason":"what changed, or why not","authority":"Authorities id, deferred only"}]} holding exactly one response per Selected finding. Use fixed only after editing the candidate to resolve the finding, disputed when the finding is not a real defect, and deferred only when an Authorities entry covers postponing it. A dispute or deferral is not a fix; leave its lines unchanged. Edit only to resolve a finding you answer fixed, and change only the lines that resolution requires. Unselected findings are out of scope: leave every other line as it is, even one that seems to break a criterion or hold another defect. Criteria apply to the lines you change.`

const resolutionContract = ` Responses holds the fixer's answer to each prior finding. Return a resolutions item for each response when possible. A missing item leaves the finding open and does not fail the review. For fixed, check resolved means the current candidate resolves the finding; cite candidate lines touched by changes since the finding first_head (its head when it has none), or since the review base only when that head cannot be read, the candidate-side deletion position for deleted lines, or the prior file range when the file was deleted. For disputed, resolved means the prior finding was not a real defect; cite its original file and overlapping lines. For deferred, resolved means the cited Decision covers postponing it; no code citation is needed. Resolved checks need a kind and reason. Report a defect that remains as a finding again.`

var resolutionKinds = map[string]string{"fixed": "fixed", "disputed": "dispute-upheld", "deferred": "deferred"}

// Automatic answers carry no authority to defer a finding.
func deferralAuthorities(r *Run) []DeferralAuthority {
	out := []DeferralAuthority{}
	if r.Pipeline == nil {
		return out
	}
	for _, d := range r.Pipeline.Decisions {
		if d.Answer != nil && d.Answer.Actor != "auto" {
			out = append(out, DeferralAuthority{ID: d.ID, Kind: d.Kind, Choice: d.Answer.Choice, Actor: d.Answer.Actor, Reason: d.Answer.Reason})
		}
	}
	return out
}

// A model can miscopy a 64-character id, so its first 8 characters name the finding.
func namedFinding(known map[string]bool, id string) string {
	if known[id] || len(id) < 8 {
		return id
	}
	var matches []string
	for candidate := range known {
		if strings.HasPrefix(candidate, id[:8]) {
			matches = append(matches, candidate)
		}
	}
	if len(matches) == 1 {
		return matches[0]
	}
	return id
}

// parseResponseItems refuses a host answer that names an unknown or repeated finding, because the host can send
// it again. A fixer cannot, so its answer drops those items, leaves their findings open and returns a note on each.
func parseResponseItems(text string, x *Repair, host bool) ([]ResolutionResponse, []string, error) {
	fields, err := exactFields([]byte(text), "responses")
	if err != nil {
		return nil, nil, errors.New("missing resolution response object")
	}
	var raw []json.RawMessage
	if json.Unmarshal(fields["responses"], &raw) != nil {
		return nil, nil, errors.New("resolution responses must be an array")
	}
	selected := map[string]bool{}
	for _, f := range x.Selected {
		selected[f.ID] = true
	}
	authorities := map[string]bool{}
	for _, a := range x.Authorities {
		authorities[a.ID] = true
	}
	seen := map[string]ResolutionResponse{}
	conflicting := map[string]bool{}
	var ignored []string
	var out []ResolutionResponse
	for _, item := range raw {
		if _, err := exactFields(item, "finding", "response", "reason", "authority"); err != nil {
			return nil, nil, errors.New("unknown resolution response fields")
		}
		var r ResolutionResponse
		if decodeStrict(item, &r) != nil {
			return nil, nil, errors.New("malformed resolution response")
		}
		if !host {
			r.Finding = namedFinding(selected, r.Finding)
			if !selected[r.Finding] {
				ignored = append(ignored, fmt.Sprintf("ignored resolution response for unknown finding %q", r.Finding))
				continue
			}
		}
		first, repeated := seen[r.Finding]
		switch {
		case !selected[r.Finding]:
			return nil, nil, fmt.Errorf("resolution response names unselected finding %q", r.Finding)
		case repeated && host:
			return nil, nil, fmt.Errorf("duplicate resolution response for %s", r.Finding)
		case host && r.Response != "fixed" && r.Response != "disputed":
			return nil, nil, fmt.Errorf("host resolution response %q is not fixed or disputed", r.Response)
		case resolutionKinds[r.Response] == "":
			return nil, nil, fmt.Errorf("resolution response %q is not fixed, disputed or deferred", r.Response)
		case !ValidText(r.Reason) && (!host || r.Response != "fixed" || r.Reason != ""):
			return nil, nil, fmt.Errorf("resolution response for %s needs a reason", r.Finding)
		case r.Response == "deferred" && !authorities[r.Authority]:
			return nil, nil, fmt.Errorf("deferred resolution response for %s cites no answered decision", r.Finding)
		case r.Response != "deferred" && r.Authority != "":
			return nil, nil, fmt.Errorf("only a deferred resolution response cites an authority")
		}
		if repeated {
			if first != r && !conflicting[r.Finding] {
				conflicting[r.Finding] = true
				ignored = append(ignored, fmt.Sprintf("ignored conflicting resolution responses for %s", r.Finding))
			}
			continue
		}
		seen[r.Finding] = r
		out = append(out, r)
	}
	out = slices.DeleteFunc(out, func(r ResolutionResponse) bool { return conflicting[r.Finding] })
	return out, ignored, nil
}

func fixedResponsesEdited(x *Repair) error {
	out, err := repository.Read(x.Worktree, "diff", "--name-only", "-z", "HEAD", "--")
	if err != nil {
		return err
	}
	edited := map[string]bool{}
	for _, name := range nulSeparatedNames(out) {
		edited[name] = true
	}
	files := map[string]string{}
	for _, f := range x.Selected {
		files[f.ID] = f.File
	}
	for _, r := range x.Responses {
		if r.Response == "fixed" && !edited[files[r.Finding]] {
			return fmt.Errorf("resolution response fixed for %s without editing %s", r.Finding, files[r.Finding])
		}
	}
	return nil
}

func anyFixed(responses []ResolutionResponse) bool {
	for _, r := range responses {
		if r.Response == "fixed" {
			return true
		}
	}
	return false
}

func pendingResponses(r *Run) (*Repair, []ResolutionResponse) {
	if r.Host != nil && r.HostResponses != nil {
		return r.HostResponses, r.HostResponses.Responses
	}
	if r.Pipeline == nil {
		return nil, nil
	}
	for i := len(r.Pipeline.Repairs) - 1; i >= 0; i-- {
		x := &r.Pipeline.Repairs[i]
		if x.Stage != "review" {
			continue
		}
		if len(x.Responses) == 0 || responsesChecked(r.Pipeline, x) {
			return nil, nil
		}
		return x, x.Responses
	}
	return nil, nil
}

func responsesChecked(p *Pipeline, repair *Repair) bool {
	for _, review := range p.Reviews {
		if review.Result == nil || len(review.Responses) != len(repair.Responses) || (!repair.StartedAt.IsZero() && !review.StartedAt.After(repair.StartedAt)) {
			continue
		}
		answers := make(map[string]ResolutionResponse, len(review.Responses))
		for _, response := range review.Responses {
			answers[response.Finding] = response
		}
		allMatched := true
		for _, response := range repair.Responses {
			if answer, ok := answers[response.Finding]; !ok || answer != response {
				allMatched = false
				break
			}
		}
		if allMatched {
			return true
		}
	}
	return false
}

func resolutionLedger(r *Run) []Resolution {
	all := slices.Clone(r.Resolutions)
	if r.Pipeline != nil {
		all = append(all, r.Pipeline.Resolutions...)
	}
	positions := make(map[string]int, len(all))
	latest := make([]Resolution, 0, len(all))
	for _, resolution := range all {
		if i, ok := positions[resolution.Finding]; ok {
			latest[i] = resolution
			continue
		}
		positions[resolution.Finding] = len(latest)
		latest = append(latest, resolution)
	}
	return latest
}

type reviewResponse struct {
	ResolutionResponse
	Prior    Finding            `json:"prior"`
	Decision *DeferralAuthority `json:"decision,omitempty"`
}

func reviewResponses(x *Repair) []reviewResponse {
	prior := map[string]Finding{}
	for _, f := range x.Selected {
		prior[f.ID] = f
	}
	var out []reviewResponse
	for _, resp := range x.Responses {
		item := reviewResponse{ResolutionResponse: resp, Prior: prior[resp.Finding]}
		for i := range x.Authorities {
			if x.Authorities[i].ID == resp.Authority {
				item.Decision = &x.Authorities[i]
			}
		}
		out = append(out, item)
	}
	return out
}

func validateResolutions(fields map[string]json.RawMessage, v *Verdict, x *Execution) error {
	raw, present := fields["resolutions"]
	if !present {
		return nil
	}
	want := map[string]bool{}
	priorByID := map[string]Finding{}
	responseKinds := map[string]string{}
	for _, prior := range x.PriorFindings {
		want[prior.ID] = true
		priorByID[prior.ID] = prior.Finding
	}
	for _, response := range x.Responses {
		want[response.Finding] = true
		responseKinds[response.Finding] = resolutionKinds[response.Response]
	}
	reported := map[string]bool{}
	for _, finding := range v.Findings {
		reported[finding.ID] = true
	}
	for id, prior := range priorByID {
		reported[id] = findingReported(prior, v.Findings)
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		v.Diagnostics = append(v.Diagnostics, "ignored resolution answer: resolutions must be an array")
		v.Resolutions = nil
		return nil
	}
	carried := func(id string) string { return namedFinding(want, id) }
	var ignoredOpen []ResolutionCheck
	counts := map[string]int{}
	for _, item := range items {
		var fields map[string]json.RawMessage
		if json.Unmarshal(item, &fields) != nil {
			continue
		}
		var finding string
		if json.Unmarshal(fields["finding"], &finding) == nil && finding != "" {
			counts[carried(finding)]++
			var check string
			if json.Unmarshal(fields["check"], &check) == nil && (check == "open" || check == "rejected") && want[carried(finding)] {
				ignoredOpen = append(ignoredOpen, ResolutionCheck{Finding: carried(finding), Check: "rejected", Reason: "answered open in an item that was otherwise ignored"})
			}
		}
	}
	valid := make([]ResolutionCheck, 0, len(items))
	for index, item := range items {
		var c ResolutionCheck
		if _, err := exactFields(item, "finding", "check", "kind", "reason", "file", "start", "end"); err != nil || decodeStrict(item, &c) != nil {
			v.Diagnostics = append(v.Diagnostics, fmt.Sprintf("ignored resolution item %d: malformed fields", index+1))
			continue
		}
		c.Finding = carried(c.Finding)
		// The reviewer is asked for resolved or open: it read "rejected" as rejecting the finding.
		switch c.Check {
		case "resolved":
			c.Check = "confirmed"
		case "open":
			c.Check = "rejected"
		}
		if !want[c.Finding] {
			v.Diagnostics = append(v.Diagnostics, fmt.Sprintf("ignored resolution for unknown finding %s", c.Finding))
			continue
		}
		if counts[c.Finding] != 1 {
			v.Diagnostics = append(v.Diagnostics, fmt.Sprintf("ignored repeated resolution for %s", c.Finding))
			continue
		}
		if (c.Check != "confirmed" && c.Check != "rejected") || !ValidText(c.Reason) {
			v.Diagnostics = append(v.Diagnostics, fmt.Sprintf("ignored invalid resolution for %s", c.Finding))
			continue
		}
		if c.Check == "confirmed" {
			if expected := responseKinds[c.Finding]; expected != "" {
				if c.Kind != expected && (expected != "dispute-upheld" || c.Kind != "not-a-problem") {
					v.Diagnostics = append(v.Diagnostics, fmt.Sprintf("ignored resolution for %s: kind does not match fixer response", c.Finding))
					continue
				}
			} else if c.Kind != "fixed" && c.Kind != "not-a-problem" {
				v.Diagnostics = append(v.Diagnostics, fmt.Sprintf("ignored resolution for %s: confirmed resolution needs a kind", c.Finding))
				continue
			}
			prior, hasPrior := priorByID[c.Finding]
			if hasPrior && (reported[c.Finding] || resolutionReported(prior, c, v.Findings)) {
				c.Check, c.Reported = "rejected", true
			} else if c.Kind != "deferred" && (!hasPrior || !resolutionEvidenceExists(x, prior, c)) {
				v.Diagnostics = append(v.Diagnostics, fmt.Sprintf("ignored resolution for %s: code evidence %s:%d-%d is missing, unchanged or invalid", c.Finding, c.File, c.Start, c.End))
				continue
			}
		}
		valid = append(valid, c)
	}
	v.Resolutions = valid
	if len(ignoredOpen) > 0 {
		v.Answers = append(slices.Clone(valid), ignoredOpen...)
	}
	for _, c := range valid {
		if c.Check != "confirmed" || c.Kind != "not-a-problem" || responseKinds[c.Finding] != "" || reported[c.Finding] {
			continue
		}
		prior, ok := priorByID[c.Finding]
		if !ok || slices.ContainsFunc(v.Dismissed, func(f Finding) bool { return f.ID == c.Finding }) {
			continue
		}
		v.Dismissed = append(v.Dismissed, prior)
		if v.DismissalReasons == nil {
			v.DismissalReasons = map[string]string{}
		}
		v.DismissalReasons[c.Finding] = c.Reason
	}
	return nil
}

// answerList is what the reviewers of a verdict said about carried findings; silence is not listed.
func answerList(v *Verdict) []ResolutionCheck {
	source := v.Answers
	if source == nil {
		source = v.Resolutions
	}
	return slices.DeleteFunc(slices.Clone(source), func(c ResolutionCheck) bool { return c.Unanswered })
}

// decideFinding alone says whether the answers about one finding leave it open or settle it. Any open answer
// keeps it open, except one from a round that did not read the file when a round that did read it answered.
func decideFinding(answers []ResolutionCheck) ResolutionCheck {
	read := slices.ContainsFunc(answers, func(c ResolutionCheck) bool { return !c.Unread })
	var settled ResolutionCheck
	for _, answer := range answers {
		unread, reported := answer.Unread, answer.Reported
		answer.Unread, answer.Reported = false, false
		switch {
		case answer.Check != "confirmed":
			if !unread || reported || !read {
				return answer
			}
		case settled.Check == "":
			settled = answer
		case settled.Kind != answer.Kind:
			return ResolutionCheck{Finding: answer.Finding, Check: "rejected", Reason: "review passes disagreed about the prior finding"}
		}
	}
	return settled
}

// settleAnswers derives the resolutions and dismissals of a verdict from its answers.
func settleAnswers(v *Verdict) {
	var ids []string
	answers := map[string][]ResolutionCheck{}
	for _, answer := range answerList(v) {
		if answers[answer.Finding] == nil {
			ids = append(ids, answer.Finding)
		}
		answers[answer.Finding] = append(answers[answer.Finding], answer)
	}
	v.Resolutions = nil
	for _, id := range ids {
		v.Resolutions = append(v.Resolutions, decideFinding(answers[id]))
	}
	dropOverruledDismissals(v)
}

// answeredChecks leaves out findings that are listed only because nobody answered them.
func answeredChecks(v *Verdict) map[string]ResolutionCheck {
	checks := map[string]ResolutionCheck{}
	for _, check := range v.Resolutions {
		if !check.Unanswered {
			checks[check.Finding] = check
		}
	}
	return checks
}

func resolutionEvidenceExists(x *Execution, prior Finding, c ResolutionCheck) bool {
	if !ValidText(c.File) || c.Start < 1 || c.End < c.Start {
		return false
	}
	if c.Kind == "fixed" {
		content, err := findingContent(x.Source.Worktree, x.Rules.Candidate, c.File)
		if err != nil {
			return false
		}
		// A deleted file has no candidate lines for a diff to touch.
		if content == nil && c.File == prior.File {
			return c.Start <= prior.End && prior.Start <= c.End && findingExisted(x, prior)
		}
		if content == nil || !resolutionEvidenceChanged(x, prior, c) {
			return false
		}
		lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
		if c.End > len(lines) {
			return resolutionDeletionTouches(x, prior, c)
		}
		for _, line := range lines[c.Start-1 : c.End] {
			if strings.TrimSpace(line) != "" {
				return true
			}
		}
		return resolutionDeletionTouches(x, prior, c)
	}
	if c.File != prior.File || c.Start > prior.End || prior.Start > c.End {
		return false
	}
	content, err := findingContent(x.Source.Worktree, x.Rules.Candidate, c.File)
	if err != nil || content == nil {
		return false
	}
	lines := strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
	if c.End > len(lines) {
		return false
	}
	for _, line := range lines[c.Start-1 : c.End] {
		if strings.TrimSpace(line) != "" {
			return true
		}
	}
	return false
}

func findingExisted(x *Execution, prior Finding) bool {
	check := *x
	check.AcceptedHeads = nil
	if prior.Head != "" {
		if _, err := findingContent(x.Source.Worktree, prior.Head, prior.File); err != nil {
			prior.Head = ""
		}
	}
	if prior.Head == "" && check.ReviewBase == "" {
		return false
	}
	_, err := findingLines(&check, prior)
	return err == nil
}

func resolutionEvidenceChanged(x *Execution, prior Finding, c ResolutionCheck) bool {
	for _, diff := range resolutionEvidenceDiffs(x, prior, c) {
		if diffRangeTouches(diff, c.Start, c.End) {
			return true
		}
	}
	return false
}

func resolutionDeletionTouches(x *Execution, prior Finding, c ResolutionCheck) bool {
	for _, diff := range resolutionEvidenceDiffs(x, prior, c) {
		for _, line := range strings.Split(diff, "\n") {
			match := hunkHeader.FindStringSubmatch(line)
			if match == nil || match[4] != "0" {
				continue
			}
			start, err := strconv.Atoi(match[3])
			if err == nil {
				anchor := max(1, start)
				if c.Start <= anchor+1 && anchor <= c.End {
					return true
				}
			}
		}
	}
	return false
}

func resolutionEvidenceDiffs(x *Execution, prior Finding, c ResolutionCheck) []string {
	heads := []string{}
	if first := firstHead(prior); first != "" {
		if _, err := findingContent(x.Source.Worktree, first, c.File); err == nil {
			heads = append(heads, first)
		}
	}
	// The review base also differs on lines this change added before the finding was reported.
	if len(heads) == 0 && x.ReviewBase != "" {
		heads = append(heads, x.ReviewBase)
	}
	var diffs []string
	for _, head := range heads {
		if diff, err := reviewDiff(x.Source.Worktree, head, x.Rules.Candidate, []string{c.File}, nil, reviewDiffLimit, "--unified=0"); err == nil {
			diffs = append(diffs, diff)
		}
	}
	return diffs
}

func diffRangeTouches(diff string, start, end int) bool {
	for _, line := range strings.Split(diff, "\n") {
		match := hunkHeader.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		newStart, err := strconv.Atoi(match[3])
		if err != nil {
			continue
		}
		newCount := 1
		if match[4] != "" {
			newCount, err = strconv.Atoi(match[4])
			if err != nil {
				continue
			}
		}
		if newCount > 0 && start <= newStart+newCount-1 && newStart <= end {
			return true
		}
		if newCount == 0 {
			anchor := max(1, newStart)
			if start <= anchor+1 && anchor <= end {
				return true
			}
		}
	}
	return false
}

func resolutionReported(prior Finding, check ResolutionCheck, reported []Finding) bool {
	return slices.ContainsFunc(reported, func(finding Finding) bool {
		return finding.ID == prior.ID || finding.File == check.File && finding.Start <= check.End && check.Start <= finding.End && priorityRank(finding.Priority) <= priorityRank(prior.Priority)
	})
}

func findingReported(prior Finding, reported []Finding) bool {
	return slices.ContainsFunc(reported, func(finding Finding) bool {
		return findingSuppresses(prior, finding)
	})
}

// A dismissed finding has left the run's list, so only its id can reopen it.
func reopens(findings, reported []Finding, id string) bool {
	if prior, ok := findingByID(findings, id); ok {
		return findingReported(prior, reported)
	}
	_, ok := findingByID(reported, id)
	return ok
}

func firstHead(f Finding) string {
	if f.FirstHead != "" {
		return f.FirstHead
	}
	return f.Head
}

// inheritFirstHeads keeps fix evidence measured from the first report of a defect,
// so reporting it again does not make its fix impossible to show.
func inheritFirstHeads(reported []Finding, prior []PriorFinding, known []Finding) {
	earlier := slices.Clone(known)
	for _, p := range prior {
		earlier = append(earlier, p.Finding)
	}
	for i := range reported {
		f := &reported[i]
		original, ok := findingByID(earlier, f.ID)
		if !ok {
			j := slices.IndexFunc(earlier, func(e Finding) bool { return findingSuppresses(e, *f) })
			if j < 0 {
				continue
			}
			original = earlier[j]
		}
		f.FirstHead = firstHead(original)
	}
}

func findingByID(findings []Finding, id string) (Finding, bool) {
	for _, finding := range findings {
		if finding.ID == id {
			return finding, true
		}
	}
	return Finding{}, false
}

func findingSuppresses(prior, reported Finding) bool {
	return prior.ID == reported.ID || prior.File == reported.File && prior.Start <= reported.End && reported.Start <= prior.End && priorityRank(reported.Priority) <= priorityRank(prior.Priority)
}

func ResolvedKinds(r *Run) map[string]string {
	out := map[string]string{}
	resolutions := resolutionLedger(r)
	labels := map[string]string{"": "fixed", "fixed": "fixed", "dispute-upheld": "not a real problem", "deferred": "deferred", "clean-review": "resolved by a clean review", "dismissed": "dismissed"}
	for _, res := range resolutions {
		if res.Reopened != "" {
			delete(out, res.Finding)
			continue
		}
		if label := labels[res.Kind]; label != "" {
			out[res.Finding] = label
		} else {
			delete(out, res.Finding)
		}
	}
	return out
}

func ResponseLines(r *Run) map[string][]string {
	out := map[string][]string{}
	var x *Repair
	if r.Pipeline != nil {
		for i := len(r.Pipeline.Repairs) - 1; i >= 0 && x == nil; i-- {
			if len(r.Pipeline.Repairs[i].Responses) > 0 {
				x = &r.Pipeline.Repairs[i]
			}
		}
	} else if r.Repair != nil && len(r.Repair.Responses) > 0 {
		x = r.Repair
	}
	if x == nil {
		return out
	}
	checks := map[string]ResolutionCheck{}
	if r.Review != nil && r.Review.Result != nil && len(r.Review.Responses) > 0 {
		for _, c := range r.Review.Result.Resolutions {
			checks[c.Finding] = c
		}
	}
	for _, resp := range x.Responses {
		line := "  Response " + resp.Response + ": " + resp.Reason
		if resp.Authority != "" {
			line += " | authority " + Short(resp.Authority)
		}
		check := "  Review check pending"
		if c, ok := checks[resp.Finding]; ok {
			check = "  Review check " + c.Check + ": " + c.Reason
		} else if r.Pipeline == nil {
			check = "  Not independently checked: one-pass never rereviews"
		}
		out[resp.Finding] = append(out[resp.Finding], line, check)
	}
	return out
}
