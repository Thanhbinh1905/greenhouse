package engine

import (
	"strings"
	"testing"
)

func TestAnUnknownFindingIDKeepsTheReviewAndClosesNothing(t *testing.T) {
	t.Parallel()
	bin, repo, home := fixture(t)
	target := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	writeFixtureFile(t, repo, "a.txt", "broken a\n")
	writeFixtureFile(t, repo, "b.txt", "broken b\n")
	commitReviewFixture(t, repo, "candidate")
	mode := `prior={p['file']:p['id'] for p in b.get('PriorFindings',[])}
fixed=lambda id,file: {'finding':id,'check':'resolved','kind':'fixed','reason':'fixed','file':file,'start':1,'end':1}
v={'head':b['Head'],'verdict':'clean','coverage':b['Paths'],'findings':[]}
if prior:
 wrong=('0' if prior['b.txt'][0]!='0' else '1')+prior['b.txt'][1:]
 v['resolutions']=[fixed(prior['a.txt'],'a.txt'),fixed(wrong,'b.txt')]
else:
 v['verdict']='findings'
 v['findings']=[{'id':'x','priority':'P1','origin':'correctness','file':f,'start':1,'end':1,'explanation':'Defect in '+f,'action':'Fix it','rule':'','head':b['Head']} for f in ('a.txt','b.txt')]
 v['resolutions']=[fixed('f'*64,'a.txt')]` + answerFromFake

	v := hostReviewWithContext(t, bin, repo, home, target, mode, "200K")
	first := v["host_result"].(map[string]any)
	if findings, _ := first["findings"].([]any); first["status"] != "outstanding-findings" || len(findings) != 2 {
		t.Fatalf("an answer about an unknown finding lost the review: status=%v reason=%v diagnostic=%v findings=%v", first["status"], first["reason"], first["diagnostic"], findings)
	}

	writeFixtureFile(t, repo, "a.txt", "good a\n")
	writeFixtureFile(t, repo, "b.txt", "good b\n")
	commitReviewFixture(t, repo, "fix")
	v = hostCall(t, bin, repo, home, v, "new", "successor", nil)
	v = hostPrepare(t, bin, repo, home, v, target, "-second")
	if v = hostCall(t, bin, repo, home, v, "review", "second-review", map[string]any{"grant": "second"}); v["outcome"] != "ok" {
		t.Fatalf("rereview refused: %v", v)
	}
	second := hostSettle(t, bin, repo, home)["host_result"].(map[string]any)
	findings, _ := second["findings"].([]any)
	if second["verdict"] != "clean" && second["verdict"] != "findings" || second["uncovered"] != nil || len(findings) != 1 || findings[0].(map[string]any)["file"] != "b.txt" {
		t.Fatalf("want only the finding with the mistyped id open: status=%v verdict=%v reason=%v uncovered=%v findings=%v", second["status"], second["verdict"], second["reason"], second["uncovered"], findings)
	}
}
