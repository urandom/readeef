package base

import (
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/urandom/readeef/content/repo/sql/db"
)

type Helper struct {
	sql db.SqlStmts
}

func NewHelper() *Helper {
	return &Helper{sql: sqlStmts}
}

func (h Helper) SQL() db.SqlStmts {
	return h.sql
}

func (h *Helper) Set(override db.SqlStmts) {
	oursPtr := reflect.ValueOf(&h.sql)
	ours := oursPtr.Elem()
	theirs := reflect.ValueOf(override)

	for i := 0; i < ours.NumField(); i++ {
		ourInner := ours.Field(i)
		theirInner := theirs.Field(i)

		if theirInner.IsValid() {
			for j := 0; j < theirInner.NumField(); j++ {
				ourField := ourInner.Field(j)
				theirField := theirInner.Field(j)

				if theirField.IsValid() && ourField.CanSet() && ourField.Kind() == reflect.String {
					s := theirField.String()
					if s != "" {
						ourField.SetString(s)
					}
				}
			}
		}
	}
}

func (h Helper) Upgrade(db *db.DB, old, new int) error {
	return nil
}

func (h Helper) CreateWithID(tx *sqlx.Tx, sql string, arg interface{}) (int64, error) {
	var id int64

	stmt, err := tx.PrepareNamed(sql)
	if err != nil {
		return 0, err
	}
	defer stmt.Close()

	res, err := stmt.Exec(arg)
	if err != nil {
		return 0, err
	}

	id, err = res.LastInsertId()
	if err != nil {
		return 0, err
	}

	return id, nil
}

func (h Helper) WhereMultipleORs(column, prefix string, length int, equal bool) string {
	orSlice := make([]string, length)
	for i := 0; i < length; i++ {
		orSlice[i] = fmt.Sprintf(":%s%d", prefix, i)
	}

	sign := "IN"
	if !equal {
		sign = "NOT IN"
	}

	return fmt.Sprintf("%s %s (%s)", column, sign, strings.Join(orSlice, ", "))
}

func (h Helper) RetryableErr(err error) bool {
	return false
}

var (
	sqlStmts = db.SqlStmts{}
)

// Upgrade4To5 stores a stable first-seen time for sync and a separate identity
// for new accounts. Existing accounts keep their login-based preference keys.
func Upgrade4To5(database *db.DB) error {
	return database.WithTx(func(tx *sqlx.Tx) error {
		if _, err := tx.Exec("ALTER TABLE users ADD COLUMN account_id TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
		// Older rows have no crawl history. Make them visible on the first sync.
		now := time.Now().UnixNano() / 1000
		if _, err := tx.Exec(fmt.Sprintf("ALTER TABLE articles ADD COLUMN crawled_at BIGINT NOT NULL DEFAULT %d", now)); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE readeef SET db_version = 5")
		return err
	})
}
