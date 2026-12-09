package store

import (
	"path/filepath"
	"testing"
)

func TestBuildBotSchemaOnExistingDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "startship.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ws := Record{ID: "workspace", Kind: "workspaces", Name: "existing"}
	if err := s.Save(ws); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("DROP INDEX build_bot_parent"); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	var index string
	if err := s.DB.QueryRow("SELECT name FROM sqlite_schema WHERE name='build_bot_parent'").Scan(&index); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(ws.ID)
	if err != nil || got.Name != ws.Name {
		t.Fatal(got, err)
	}
	bot := Record{ID: "bot", Kind: "build_bots", Name: "CI", WorkspaceID: ws.ID, Parent: ws.ID, BuildBot: &BuildBotConfig{Source: "tasks"}}
	if err := s.Save(bot); err != nil {
		t.Fatal(err)
	}
	list, err := s.BuildBotRecords("build_bots", ws.ID)
	if err != nil || len(list) != 1 || list[0].BuildBot.Source != "tasks" {
		t.Fatal(list, err)
	}
}
