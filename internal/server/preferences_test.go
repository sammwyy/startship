package server

import (
	"encoding/json"
	"testing"
)

func TestUserPreferences(t *testing.T) {
	a := testServer(t)
	for _, name := range []string{"alice", "bob"} {
		if _, err := a.createUser(name, "password123"); err != nil {
			t.Fatal(err)
		}
	}
	h := a.api()
	alice := accountLogin(t, h, "alice", "password123")
	bob := accountLogin(t, h, "bob", "password123")
	read := func(cookie any) userPreferences {
		t.Helper()
		var p userPreferences
		w := accountRequest(t, h, "GET", "me/preferences", "", alice, 200)
		if cookie != nil {
			w = accountRequest(t, h, "GET", "me/preferences", "", bob, 200)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := read(nil); p.Sidebar.Favorites == nil || p.Sidebar.Hidden == nil || len(p.Sidebar.Favorites)+len(p.Sidebar.Hidden) != 0 {
		t.Fatalf("defaults = %+v", p)
	}
	accountRequest(t, h, "PUT", "me/preferences", `{"sidebar":{"favorites":["project:logs","workspace:map","project:logs"],"hidden":["workspace:map","project:cron"]}}`, alice, 200)
	p := read(nil)
	if got, _ := json.Marshal(p.Sidebar); string(got) != `{"favorites":["project:logs","workspace:map"],"hidden":["project:cron"]}` {
		t.Fatalf("saved = %s", got)
	}
	if other := read(true); len(other.Sidebar.Favorites) != 0 {
		t.Fatal("preferences leaked to another user")
	}
	for _, body := range []string{`{`, `{"sidebar":{"favorites":["system:nodes"]}}`, `{"sidebar":{"hidden":["project:Logs"]}}`} {
		accountRequest(t, h, "PUT", "me/preferences", body, alice, 400)
	}
	accountRequest(t, h, "DELETE", "me/preferences", "", alice, 405)
	if got, _ := json.Marshal(read(nil).Sidebar); string(got) != `{"favorites":["project:logs","workspace:map"],"hidden":["project:cron"]}` {
		t.Fatalf("rejected update changed preferences: %s", got)
	}
}
