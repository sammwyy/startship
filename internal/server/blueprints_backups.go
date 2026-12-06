package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/backup"
	"github.com/sammwyy/startship/internal/store"
)

type blueprintBackups struct {
	Destinations []blueprintBackupDestination `json:"destinations,omitempty"`
	Policies     []blueprintBackupPolicy      `json:"policies,omitempty"`
}

type blueprintBackupDestination struct {
	Key         string                `json:"key"`
	Name        string                `json:"name"`
	Kind        string                `json:"kind"`
	Enabled     bool                  `json:"enabled"`
	S3          *backup.S3Config      `json:"s3,omitempty"`
	Credentials *backup.S3Credentials `json:"credentials,omitempty"`
}

type blueprintBackupPolicy struct {
	Service      string `json:"service"`
	Destination  string `json:"destination"`
	Enabled      bool   `json:"enabled"`
	Schedule     string `json:"schedule,omitempty"`
	Timezone     string `json:"timezone,omitempty"`
	KeepCount    int    `json:"keep_count"`
	KeepDays     int    `json:"keep_days"`
	BeforeDeploy string `json:"before_deploy,omitempty"`
	Consistency  string `json:"consistency,omitempty"`
	VerifyMode   string `json:"verify_mode,omitempty"`
}

func blueprintDestinationRows(tx *store.Tx, workspace string) ([]backupDestination, error) {
	rows, err := tx.Query("SELECT "+destinationColumns+" FROM backup_destinations d WHERE d.workspace_id=? ORDER BY lower(d.name)", workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []backupDestination
	for rows.Next() {
		d, err := scanDestination(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, d)
	}
	return result, rows.Err()
}

func exportBlueprintBackups(tx *store.Tx, ws, selected string, perms map[string]bool, services map[string]string, out *stackBlueprint) error {
	destinations, err := blueprintDestinationRows(tx, ws)
	if err != nil {
		return err
	}
	result := blueprintBackups{}
	used := map[string]bool{}
	keys := map[string]string{}
	for i, d := range destinations {
		keys[d.ID] = fmt.Sprintf("destination-%d", i+1)
	}
	rows, err := tx.Query(`SELECT id,resource_id FROM backup_targets WHERE workspace_id=? AND kind='managed_service'
		AND environment_id IS NULL ORDER BY id`, ws)
	if err != nil {
		return err
	}
	targets := map[string]string{}
	for rows.Next() {
		var id, resource string
		if err := rows.Scan(&id, &resource); err != nil {
			rows.Close()
			return err
		}
		targets[id] = resource
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, s := range out.Services {
		for id, resource := range targets {
			if services[resource] != s.Key {
				continue
			}
			p, err := scanPolicy(tx.QueryRow("SELECT "+policyColumns+" FROM backup_policies WHERE target_id=?", id))
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			used[p.DestinationID] = true
			result.Policies = append(result.Policies, blueprintBackupPolicy{s.Key, keys[p.DestinationID], p.Enabled, p.Schedule,
				p.Timezone, p.KeepCount, p.KeepDays, p.BeforeDeploy, p.Consistency, p.VerifyMode})
		}
	}
	for _, d := range destinations {
		if selected != "" && !used[d.ID] {
			continue
		}
		v := blueprintBackupDestination{Key: keys[d.ID], Name: d.Name, Kind: d.Kind, Enabled: d.Enabled}
		if d.Kind == "s3" {
			v.S3 = new(backup.S3Config)
			if err := json.Unmarshal(d.Config, v.S3); err != nil {
				return err
			}
			if !v.S3.IAM {
				scope := "backup." + v.Key
				v.Credentials = &backup.S3Credentials{AccessKeyID: blueprintPlaceholder(scope + ".access_key_id"), SecretAccessKey: blueprintPlaceholder(scope + ".secret_access_key")}
			}
		}
		result.Destinations = append(result.Destinations, v)
	}
	if len(result.Destinations)+len(result.Policies) > 0 {
		if !perms["backup_destinations.manage"] || !perms["backups.manage"] {
			return errBlueprintForbidden
		}
		out.Backups = &result
	}
	return nil
}

func (a *Server) planBlueprintBackups(tx *store.Tx, p *blueprintPlanner, ws string, b blueprintBackups, services map[string]string, now time.Time) error {
	if len(b.Destinations)+len(b.Policies) == 0 {
		return nil
	}
	if !p.perms["backup_destinations.manage"] || !p.perms["backups.manage"] || len(b.Policies) > 0 && !p.perms["services.manage"] {
		return errBlueprintForbidden
	}
	previous, err := blueprintDestinationRows(tx, ws)
	if err != nil {
		return err
	}
	old, names := map[string]backupDestination{}, map[string]bool{}
	for _, d := range previous {
		key := strings.ToLower(d.Name)
		old[key], names[key] = d, true
	}
	destinations, ready := map[string]string{}, map[string]bool{}
	for _, v := range b.Destinations {
		if err := blueprintUniqueKey(destinations, v.Key); err != nil {
			return err
		}
		displayName, err := validDestinationName(p.request.Prefix + v.Name)
		if err != nil {
			return invalidBlueprint(err.Error())
		}
		name, active, err := p.named("backup destination", displayName, names, func(string) bool { return true }, false, strings.ToLower)
		if err != nil {
			return err
		}
		if !active {
			continue
		}
		displayName = name
		change := len(p.preview.Changes) - 1
		prior := old[strings.ToLower(displayName)]
		update := prior.ID != "" && p.request.Mode == "sync"
		if prior.ID != "" && !update {
			p.preview.Changes[change].Action, p.preview.Changes[change].Reason = "conflict", "destination names are case-insensitive"
			p.preview.CanApply = false
			continue
		}
		id := randomID()
		if update {
			id = prior.ID
			if prior.Kind != v.Kind {
				p.preview.Changes[change].Action, p.preview.Changes[change].Reason = "conflict", "an existing destination cannot change kind"
				p.preview.CanApply = false
				continue
			}
		}
		destinations[v.Key], ready[v.Key] = id, v.Enabled
		var config json.RawMessage
		var oldCredential, newCredential string
		switch v.Kind {
		case "local":
			if v.S3 != nil || v.Credentials != nil {
				return invalidBlueprint("local backup destinations do not accept S3 configuration")
			}
			config = prior.Config
			if !update {
				config, _ = json.Marshal(localDestinationConfig{Path: filepath.Join(a.backupLocalRoots()[0], ws, id)})
				config, err = a.validateLocalDestination(tx, ws, id, config, false)
			}
		case "s3":
			raw, _ := json.Marshal(v.S3)
			var s3 backup.S3Config
			config, s3, err = validS3Config(raw)
			if err != nil {
				break
			}
			if s3.IAM {
				if v.Credentials != nil {
					return invalidBlueprint("IAM destinations do not accept static credentials")
				}
				break
			}
			if v.Credentials == nil {
				return invalidBlueprint("S3 destinations require credential placeholders or IAM")
			}
			previous := backup.S3Credentials{}
			if update && prior.credentialID != "" {
				oldCredential, err = a.readSecret(tx, prior.credentialID)
				if err != nil {
					return err
				}
				if err := json.Unmarshal([]byte(oldCredential), &previous); err != nil {
					return err
				}
				p.reuse = map[string]string{v.Credentials.AccessKeyID: previous.AccessKeyID, v.Credentials.SecretAccessKey: previous.SecretAccessKey}
			}
			access, err := p.secret(v.Credentials.AccessKeyID, "blueprint-access", true)
			if err != nil {
				return err
			}
			secret, err := p.secret(v.Credentials.SecretAccessKey, "blueprint-secret", true)
			p.reuse = nil
			if err != nil {
				return err
			}
			creds := backup.S3Credentials{AccessKeyID: access, SecretAccessKey: secret}
			if err := validCredentials(&creds); err != nil {
				return invalidBlueprint(err.Error())
			}
			encoded, _ := json.Marshal(creds)
			newCredential = string(encoded)
		default:
			return invalidBlueprint("backup destination kind must be local or s3")
		}
		if err != nil {
			return invalidBlueprint(err.Error())
		}
		sameCredentials := oldCredential == newCredential && (newCredential != "" || prior.credentialID == "")
		if update && prior.Enabled == v.Enabled && jsonEqual(prior.Config, config) && sameCredentials {
			p.preview.Changes[change].Action = "unchanged"
			continue
		}
		p.extra = append(p.extra, func(tx *store.Tx) error {
			if v.Kind == "local" && !update {
				if _, err := a.validateLocalDestination(tx, ws, id, config, true); err != nil {
					return err
				}
			}
			var credential any
			if newCredential != "" {
				credential = prior.credentialID
				if !sameCredentials {
					sid, err := a.sealSecret(tx, ws, backupCredentialPurpose, newCredential)
					if err != nil {
						return err
					}
					credential = sid
				}
			}
			_, err := tx.Exec(`INSERT INTO backup_destinations(id,workspace_id,name,kind,config,credential_id,enabled,created_at)
				VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET config=excluded.config,credential_id=excluded.credential_id,
				enabled=excluded.enabled,verified_at=NULL,last_error=''`, id, ws, displayName, v.Kind, string(config), credential, v.Enabled, now.Unix())
			return err
		})
	}
	seen := map[string]bool{}
	for _, v := range b.Policies {
		serviceID, serviceKnown := services[v.Service]
		destinationID, destKnown := destinations[v.Destination]
		if !serviceKnown || !destKnown || seen[v.Service] {
			return invalidBlueprint("invalid or duplicate backup policy references")
		}
		seen[v.Service] = true
		if serviceID == "" || destinationID == "" {
			p.change("backup policy", v.Service, "skip", "dependency will not be created")
			continue
		}
		if v.Enabled && !ready[v.Destination] {
			p.change("backup policy", v.Service, "conflict", "enable the destination before enabling its policy")
			continue
		}
		if !p.backupServices[serviceID] {
			p.change("backup policy", v.Service, "conflict", "backup policy requires a volume-backed service")
			continue
		}
		if err := p.planBlueprintBackupPolicy(tx, ws, serviceID, destinationID, v, now); err != nil {
			return err
		}
	}
	return nil
}

func (p *blueprintPlanner) planBlueprintBackupPolicy(tx *store.Tx, ws, serviceID, destinationID string, v blueprintBackupPolicy, now time.Time) error {
	if v.Timezone == "" {
		v.Timezone = "UTC"
	}
	if v.BeforeDeploy == "" {
		v.BeforeDeploy = "off"
	}
	if v.Consistency == "" {
		v.Consistency = backup.ConsistencyPaused
	}
	if v.VerifyMode == "" {
		v.VerifyMode = "full"
	}
	v.Schedule = strings.Join(strings.Fields(v.Schedule), " ")
	if v.KeepCount < 1 || v.KeepCount > 1000 || v.KeepDays < 1 || v.KeepDays > 3650 ||
		!contains([]string{"off", "advisory", "required"}, v.BeforeDeploy) ||
		!contains([]string{backup.ConsistencyPaused, backup.ConsistencyStopped}, v.Consistency) ||
		!contains([]string{"size", "full"}, v.VerifyMode) {
		return invalidBlueprint("invalid backup retention, deployment, consistency or verification policy")
	}
	due, err := nextPolicyDue(v.Schedule, v.Timezone, now)
	if err != nil {
		return invalidBlueprint(err.Error())
	}
	if !v.Enabled {
		due = nil
	}
	targetID := ""
	err = tx.QueryRow("SELECT id FROM backup_targets WHERE workspace_id=? AND kind='managed_service' AND resource_id=? AND environment_id IS NULL", ws, serviceID).Scan(&targetID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if targetID == "" {
		targetID = randomID()
	}
	old, err := scanPolicy(tx.QueryRow("SELECT "+policyColumns+" FROM backup_policies WHERE target_id=?", targetID))
	action := "create"
	if err == nil {
		action = "update"
		if old.DestinationID == destinationID && old.Enabled == v.Enabled && old.Schedule == v.Schedule && old.Timezone == v.Timezone &&
			old.KeepCount == v.KeepCount && old.KeepDays == v.KeepDays && old.BeforeDeploy == v.BeforeDeploy && old.Consistency == v.Consistency && old.VerifyMode == v.VerifyMode {
			p.change("backup policy", v.Service, "unchanged", "")
			return nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	p.change("backup policy", v.Service, action, "")
	p.extra = append(p.extra, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO backup_targets(id,workspace_id,kind,resource_id,adapter)
			VALUES(?,?,'managed_service',?,?) ON CONFLICT DO NOTHING`, targetID, ws, serviceID, backupAdapter); err != nil {
			return err
		}
		settings, _ := json.Marshal(map[string]string{"timezone": v.Timezone})
		_, err := tx.Exec(`INSERT INTO backup_policies(id,target_id,workspace_id,destination_id,enabled,schedule,next_due,keep_count,keep_days,before_deploy,consistency,verify_mode,settings)
			VALUES(?,?,?,?,?,nullif(?,''),?,?,?,?,?,?,?) ON CONFLICT(target_id) DO UPDATE SET destination_id=excluded.destination_id,
			enabled=excluded.enabled,schedule=excluded.schedule,next_due=excluded.next_due,keep_count=excluded.keep_count,keep_days=excluded.keep_days,
			before_deploy=excluded.before_deploy,consistency=excluded.consistency,verify_mode=excluded.verify_mode,settings=excluded.settings`,
			randomID(), targetID, ws, destinationID, v.Enabled, v.Schedule, due, v.KeepCount, v.KeepDays, v.BeforeDeploy, v.Consistency, v.VerifyMode, string(settings))
		return err
	})
	return nil
}
