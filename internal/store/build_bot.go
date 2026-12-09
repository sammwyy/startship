package store

type BuildBotTask struct {
	Name      string            `json:"name"`
	Runner    string            `json:"runner"`
	Image     string            `json:"image,omitempty"`
	Steps     []string          `json:"steps"`
	Env       map[string]string `json:"env,omitempty"`
	Artifacts []string          `json:"artifacts,omitempty"`
}

type BuildBotConfig struct {
	Trigger        string         `json:"trigger"`
	Source         string         `json:"source"`
	Workflow       string         `json:"workflow,omitempty"`
	Tasks          []BuildBotTask `json:"tasks,omitempty"`
	Version        string         `json:"version"`
	VersionFile    string         `json:"version_file,omitempty"`
	VersionPattern string         `json:"version_pattern,omitempty"`
	Public         bool           `json:"public"`
	SHA256Summary  bool           `json:"sha256_summary"`
	MD5Summary     bool           `json:"md5_summary"`
	PreservePaths  bool           `json:"preserve_paths"`
	GitHubStatus   bool           `json:"github_status"`
	GitHubRelease  bool           `json:"github_release"`
}

type BuildBotArtifact struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
	MD5    string `json:"md5"`
}

type BuildBotResult struct {
	Ref       string             `json:"ref,omitempty"`
	Tag       string             `json:"tag,omitempty"`
	Version   string             `json:"version,omitempty"`
	Delivery  string             `json:"delivery,omitempty"`
	Artifacts []BuildBotArtifact `json:"artifacts,omitempty"`
}

func (s *Store) BuildBotRecords(kind, parent string) ([]Record, error) {
	rows, err := s.DB.Query(`SELECT kind,owner,parent,json_remove(body,'$.log') FROM records
		WHERE kind=? AND parent=? AND kind IN ('build_bots','build_bot_runs') ORDER BY rowid DESC`, kind, parent)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Record{}
	for rows.Next() {
		r, err := readRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
