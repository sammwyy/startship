package store

import "database/sql"

type Tx struct {
	sql     *sql.Tx
	changes []recordChange
}

type recordChange struct {
	record  Record
	deleted bool
}

func (s *Store) Tx(fn func(*Tx) error) error {
	s.Lock()
	defer s.Unlock()
	sqlTx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer sqlTx.Rollback()
	tx := &Tx{sql: sqlTx}
	if err := fn(tx); err != nil {
		return err
	}
	if err := sqlTx.Commit(); err != nil {
		return err
	}
	for _, change := range tx.changes {
		if !change.deleted {
			s.Notify(change.record)
		} else if s.OnChange != nil {
			s.OnChange(change.record, true)
		}
	}
	return nil
}

func (tx *Tx) Exec(query string, args ...any) (sql.Result, error) {
	return tx.sql.Exec(query, args...)
}

func (tx *Tx) QueryRow(query string, args ...any) *sql.Row {
	return tx.sql.QueryRow(query, args...)
}

func (tx *Tx) Query(query string, args ...any) (*sql.Rows, error) {
	return tx.sql.Query(query, args...)
}

func (tx *Tx) Get(id string) (Record, error) {
	return readRecord(tx.QueryRow(getRecordSQL, id))
}

func (tx *Tx) Save(r Record) error {
	if err := saveRecord(tx, r); err != nil {
		return err
	}
	tx.changes = append(tx.changes, recordChange{record: r})
	return nil
}

func (tx *Tx) Delete(r Record) error {
	if _, err := tx.Exec("DELETE FROM records WHERE id=?", r.ID); err != nil {
		return err
	}
	tx.changes = append(tx.changes, recordChange{record: r, deleted: true})
	return nil
}

func (tx *Tx) List(kind, owner string) ([]Record, error) {
	rows, err := tx.Query(listRecordsSQL, kind, owner, owner)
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
