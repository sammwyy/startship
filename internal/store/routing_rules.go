package store

import (
	"database/sql"
	"errors"
)

func (tx *Tx) EnvironmentRoutingRules(environment string) (string, error) {
	var rules string
	err := tx.QueryRow("SELECT rules FROM environment_routing_rules WHERE environment_id=?", environment).Scan(&rules)
	if errors.Is(err, sql.ErrNoRows) {
		return "[]", nil
	}
	return rules, err
}

func (tx *Tx) SetEnvironmentRoutingRules(environment, rules string) error {
	if rules == "[]" {
		_, err := tx.Exec("DELETE FROM environment_routing_rules WHERE environment_id=?", environment)
		return err
	}
	_, err := tx.Exec(`INSERT INTO environment_routing_rules(environment_id,rules) VALUES (?,?)
		ON CONFLICT(environment_id) DO UPDATE SET rules=excluded.rules`, environment, rules)
	return err
}

func (s *Store) AllEnvironmentRoutingRules() (map[string]string, error) {
	rows, err := s.DB.Query("SELECT environment_id,rules FROM environment_routing_rules")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rules map[string]string
	for rows.Next() {
		var id, body string
		if err := rows.Scan(&id, &body); err != nil {
			return nil, err
		}
		if rules == nil {
			rules = make(map[string]string)
		}
		rules[id] = body
	}
	return rules, rows.Err()
}
