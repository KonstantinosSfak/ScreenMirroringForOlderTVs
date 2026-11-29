package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

func setupProfiles(t *testing.T) {
	t.Chdir(t.TempDir())
	resetProfilesForTest()
}

func postProfile(body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/tv-profile", strings.NewReader(body))
	req.RemoteAddr = "1.2.3.4:5"
	w := httptest.NewRecorder()
	handleProfilePost(w, req)
	return w
}

func getProfile(model string) map[string]any {
	req := httptest.NewRequest("GET", "/tv-profile?model="+model, nil)
	w := httptest.NewRecorder()
	handleProfileGet(w, req)
	var m map[string]any
	json.Unmarshal(w.Body.Bytes(), &m)
	return m
}

func player(m map[string]any, name string) map[string]any {
	return m["players"].(map[string]any)[name].(map[string]any)
}

func TestUnknownModel(t *testing.T) {
	setupProfiles(t)
	if m := getProfile("nope"); len(m) != 0 {
		t.Fatalf("want {}, got %v", m)
	}
}

func TestPostThenGet(t *testing.T) {
	setupProfiles(t)
	w := postProfile(`{"model":"jvc1","info":{"vendor":"JVC"},"player":"oipf","works":true,"target":0.5,"floor":0.4}`)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	m := getProfile("jvc1")
	p := player(m, "oipf")
	if p["works"] != true || p["target"] != 0.5 || p["floor"] != 0.4 || p["reports"] != 1.0 {
		t.Fatalf("bad profile %v", p)
	}
	if m["info"].(map[string]any)["vendor"] != "JVC" {
		t.Fatal("info missing")
	}
}

func TestBadRequests(t *testing.T) {
	setupProfiles(t)
	if c := postProfile(`{"model":"a","player":"flash"}`).Code; c != 400 {
		t.Fatal("bad player", c)
	}
	if c := postProfile(`{"player":"oipf"}`).Code; c != 400 {
		t.Fatal("missing model", c)
	}
	if c := postProfile(`{"model":"` + strings.Repeat("x", 201) + `","player":"oipf"}`).Code; c != 400 {
		t.Fatal("long model", c)
	}
}

func TestOutOfRangeIgnored(t *testing.T) {
	setupProfiles(t)
	postProfile(`{"model":"m","player":"video","target":99,"floor":0.01}`)
	p := player(getProfile("m"), "video")
	if _, ok := p["target"]; ok {
		t.Fatal("target should be ignored")
	}
	if _, ok := p["floor"]; ok {
		t.Fatal("floor should be ignored")
	}
	if p["reports"] != 1.0 {
		t.Fatal("report should still count")
	}
}

func TestSecondPostKeepsFields(t *testing.T) {
	setupProfiles(t)
	postProfile(`{"model":"m","info":{"vendor":"V","ua":"U"},"player":"oipf","works":true,"target":0.5}`)
	postProfile(`{"model":"m","info":{"vendor":"W"},"player":"oipf","floor":0.3}`)
	m := getProfile("m")
	p := player(m, "oipf")
	if p["reports"] != 2.0 || p["works"] != true || p["target"] != 0.5 || p["floor"] != 0.3 {
		t.Fatalf("bad %v", p)
	}
	info := m["info"].(map[string]any)
	if info["vendor"] != "W" || info["ua"] != "U" {
		t.Fatalf("bad info %v", info)
	}
}

func TestReloadFromFile(t *testing.T) {
	setupProfiles(t)
	postProfile(`{"model":"m","player":"oipf","works":false,"target":1.5}`)
	resetProfilesForTest() // like a server restart
	p := player(getProfile("m"), "oipf")
	if p["works"] != false || p["target"] != 1.5 || p["reports"] != 1.0 {
		t.Fatalf("not reloaded: %v", p)
	}
}

func TestBrokenFileStartsEmpty(t *testing.T) {
	setupProfiles(t)
	writeFileForTest(t, "tv-profiles.json", "{not json")
	if m := getProfile("m"); len(m) != 0 {
		t.Fatal(m)
	}
	if postProfile(`{"model":"m","player":"oipf"}`).Code != http.StatusOK {
		t.Fatal("post should work after broken file")
	}
}

func TestConcurrentPosts(t *testing.T) {
	setupProfiles(t)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			postProfile(`{"model":"m","player":"oipf","target":0.5}`)
			getProfile("m")
		}()
	}
	wg.Wait()
	if r := player(getProfile("m"), "oipf")["reports"]; r != 20.0 {
		t.Fatalf("reports = %v", r)
	}
}

func writeFileForTest(t *testing.T, name, content string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestHandEditedFileIsRepaired(t *testing.T) {
	setupProfiles(t)
	// An empty entry and a model without "players" (e.g. edited by hand).
	os.WriteFile(profilesFile, []byte(`{"gone":null,"m":{"model":"m","players":null}}`), 0o644)
	if w := postProfile(`{"model":"m","player":"oipf","works":true}`); w.Code != http.StatusOK {
		t.Fatalf("POST after loading a hand-edited file: status %d", w.Code)
	}
	if m := getProfile("gone"); len(m) != 0 {
		t.Fatalf("an empty entry should read as unknown ({}), got %v", m)
	}
	// The store must still answer afterwards (it must not stay locked).
	if got := player(getProfile("m"), "oipf")["works"]; got != true {
		t.Fatalf("works = %v, want true", got)
	}
}

func TestUnreadableFileIsKept(t *testing.T) {
	setupProfiles(t)
	os.WriteFile(profilesFile, []byte(`{not json`), 0o644)
	postProfile(`{"model":"m","player":"video","target":1}`)
	if data, err := os.ReadFile(profilesFile + ".bad"); err != nil || string(data) != `{not json` {
		t.Fatalf("the unreadable file should be kept as %s.bad, got %q, %v", profilesFile, data, err)
	}
}

func TestWorkedAndFailedAreCounted(t *testing.T) {
	setupProfiles(t)
	postProfile(`{"model":"m","player":"oipf","works":false}`)
	postProfile(`{"model":"m","player":"oipf","works":true}`)
	postProfile(`{"model":"m","player":"oipf","works":false}`)
	pl := player(getProfile("m"), "oipf")
	if pl["worked"] != 1.0 || pl["failed"] != 2.0 || pl["works"] != false {
		t.Fatalf("got worked=%v failed=%v works=%v, want 1, 2, false", pl["worked"], pl["failed"], pl["works"])
	}
}
