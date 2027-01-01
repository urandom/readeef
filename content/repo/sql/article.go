package sql

import (
	"database/sql"
	"fmt"
	"strings"
	"text/template"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/pkg/errors"
	"github.com/urandom/readeef/content"
	"github.com/urandom/readeef/content/repo/sql/db"
	"github.com/urandom/readeef/log"
	"github.com/urandom/readeef/pool"
)

var (
	getArticlesUserlessTemplate *template.Template
	getArticlesTemplate         *template.Template
	getArticleIDsTemplate       *template.Template
	articleCountTemplate        *template.Template
	readStateInsertTemplate     *template.Template
	readStateDeleteTemplate     *template.Template
	favoriteStateInsertTemplate *template.Template
	favoriteStateDeleteTemplate *template.Template
)

type articleRepo struct {
	db           *db.DB
	trackChanges bool

	log log.Log
}

type getArticlesData struct {
	Columns string
	Join    string
	Where   string
	Order   string
	Limit   string
}

const (
	userLogin         = "user_login"
	beforeID          = "before_id"
	afterID           = "after_id"
	beforeDate        = "before_date"
	afterDate         = "after_date"
	beforeScore       = "before_score"
	afterScore        = "after_score"
	idPrefix          = "id"
	feedIDPRefix      = "feed_id"
	limit             = "limit"
	offset            = "offset"
	filterURLPrefix   = "filterURL"
	filterTitlePrefix = "filterTitle"
	filterIDPrefix    = "filterID"
)

// ForUser returns all user articles restricted by the QueryOptions
func (r articleRepo) ForUser(user content.User, opts ...content.QueryOpt) ([]content.Article, error) {
	articles := []content.Article{}

	if err := user.Validate(); err != nil {
		return articles, errors.WithMessage(err, "validating user")
	}

	o := content.QueryOptions{}
	o.Apply(opts)

	r.log.Infof("Getting articles for user %s", user)

	articles, err := getArticles(user.Login, r.db, r.log, o)
	if err != nil {
		err = errors.Wrapf(err, "getting articles for user %s", user)
	}

	return articles, err
}

func (r articleRepo) All(opts ...content.QueryOpt) ([]content.Article, error) {
	o := content.QueryOptions{}
	o.Apply(opts)

	r.log.Infof("Getting all articles")

	var err error
	if getArticlesUserlessTemplate == nil {
		getArticlesUserlessTemplate, err = template.New("userless-articles").
			Parse(r.db.SQL().Article.GetUserlessTemplate)

		if err != nil {
			return []content.Article{}, errors.Wrap(err, "generating get-articles-userless template")
		}
	}

	renderData := getArticlesData{}
	if o.IncludeScores {
		renderData.Columns += ", asco.score"
	}

	var args map[string]interface{}
	renderData.Join, renderData.Where, renderData.Order, renderData.Limit, args = constructSQLQueryOptions("", o, r.db)

	buf := pool.Buffer.Get()
	defer pool.Buffer.Put(buf)

	if err = getArticlesUserlessTemplate.Execute(buf, renderData); err != nil {
		return []content.Article{}, errors.Wrap(err, "executing get-articles-userless template")
	}

	sql := buf.String()
	var articles []content.Article

	r.log.Debugf("Articles SQL:\n%s\nArgs:%v\n", sql, args)

	if err = r.db.WithNamedStmt(sql, nil, func(stmt *sqlx.NamedStmt) error {
		return stmt.Select(&articles, args)
	}); err != nil {
		err = errors.Wrap(err, "getting articles")
	}

	return articles, err
}

func (r articleRepo) Count(user content.User, opts ...content.QueryOpt) (int64, error) {
	if err := user.Validate(); err != nil {
		return 0, errors.WithMessage(err, "validating user")
	}

	o := content.QueryOptions{}
	o.Apply(opts)

	r.log.Infof("Getting articles count")

	s := r.db.SQL()

	var err error
	if articleCountTemplate == nil {
		articleCountTemplate, err = template.New("article-count-sql").
			Parse(s.Article.CountTemplate)

		if err != nil {
			return 0, errors.Wrap(err, "generating article-count template")
		}
	}

	var login content.Login
	var renderData getArticlesData

	if user.Login != "" {
		renderData.Join += s.Article.CountUserFeedsJoin
		login = user.Login
	}

	if o.FavoriteOnly || o.NonFavoriteOnly {
		renderData.Join += s.Article.StateFavoriteJoin
	}
	if o.ReadOnly || o.UnreadOnly {
		renderData.Join += s.Article.StateUnreadJoin
	}

	o.IncludeScores = false
	o.UnreadFirst = false

	join, where, _, _, args := constructSQLQueryOptions(login, o, r.db)

	renderData.Join += join
	renderData.Where = where

	buf := pool.Buffer.Get()
	defer pool.Buffer.Put(buf)

	if err := articleCountTemplate.Execute(buf, renderData); err != nil {
		return 0, errors.Wrap(err, "executing article-count template")
	}

	var count int64
	r.log.Debugf("Article count SQL:\n%s\nArgs:%v\n", buf.String(), args)

	if err = r.db.WithNamedStmt(buf.String(), nil, func(stmt *sqlx.NamedStmt) error {
		return stmt.Get(&count, args)
	}); err != nil {
		return 0, errors.Wrap(err, "getting article count")
	}

	return count, nil
}

func (r articleRepo) IDs(user content.User, opts ...content.QueryOpt) ([]content.ArticleID, error) {
	if err := user.Validate(); err != nil {
		return []content.ArticleID{}, errors.WithMessage(err, "validating user")
	}

	o := content.QueryOptions{}
	o.Apply(opts)

	r.log.Infof("Getting article ids")

	s := r.db.SQL()

	var err error
	if getArticleIDsTemplate == nil {
		getArticleIDsTemplate, err = template.New("article-ids-sql").
			Parse(s.Article.GetIDsTemplate)

		if err != nil {
			return []content.ArticleID{}, errors.Wrap(err, "generating article-ids template")
		}
	}

	var login content.Login
	var renderData getArticlesData

	if user.Login != "" {
		renderData.Join += s.Article.CountUserFeedsJoin
		login = user.Login
	}

	if o.FavoriteOnly || o.NonFavoriteOnly {
		renderData.Join += s.Article.StateFavoriteJoin
	}
	if o.ReadOnly || o.UnreadOnly || o.UnreadFirst || o.SortField == content.SortByStatus {
		renderData.Join += s.Article.StateUnreadJoin
	}

	if o.UnreadFirst {
		renderData.Columns += ", " + s.Article.StateReadColumn
	}

	o.IncludeScores = false

	join, where, order, limit, args := constructSQLQueryOptions(login, o, r.db)

	renderData.Join += join
	renderData.Where = where
	renderData.Order = order
	renderData.Limit = limit

	buf := pool.Buffer.Get()
	defer pool.Buffer.Put(buf)

	if err := getArticleIDsTemplate.Execute(buf, renderData); err != nil {
		return []content.ArticleID{}, errors.Wrap(err, "executing article-count template")
	}

	var ids []content.ArticleID
	r.log.Debugf("Article ids SQL:\n%s\nArgs:%v\n", buf.String(), args)

	if err = r.db.WithNamedStmt(buf.String(), nil, func(stmt *sqlx.NamedStmt) error {
		return stmt.Select(&ids, args)
	}); err != nil {
		return []content.ArticleID{}, errors.Wrap(err, "getting article ids")
	}

	return ids, nil
}

func (r articleRepo) Read(
	state bool,
	user content.User,
	opts ...content.QueryOpt,
) error {
	return r.setState(readState, state, user, opts)
}

func (r articleRepo) Favor(
	state bool,
	user content.User,
	opts ...content.QueryOpt,
) error {
	return r.setState(favoriteState, state, user, opts)
}

type staleArgs struct {
	InsertDate time.Time `db:"insert_date"`
}

func (r articleRepo) RemoveStaleUnreadRecords() error {
	r.log.Infof("Removing stale unread article records")

	cutoff := time.Now().AddDate(0, -1, 0)
	if r.trackChanges {
		return r.applyTrackedState(
			"SELECT user_login, article_id, :changed_at FROM users_articles_unread WHERE insert_date < :insert_date",
			r.db.SQL().Article.DeleteStaleUnreadRecords,
			map[string]interface{}{"insert_date": cutoff},
		)
	}

	if err := r.db.WithNamedStmt(
		r.db.SQL().Article.DeleteStaleUnreadRecords,
		nil,
		func(stmt *sqlx.NamedStmt) error {
			_, err := stmt.Exec(staleArgs{cutoff})
			return err
		},
	); err != nil {
		return errors.Wrap(err, "removing stale unread article records")
	}

	return nil
}

func getArticles(login content.Login, dbo *db.DB, log log.Log, opts content.QueryOptions) ([]content.Article, error) {
	var err error
	if getArticlesTemplate == nil {
		getArticlesTemplate, err = template.New("get-articles-sql").
			Parse(dbo.SQL().Article.GetTemplate)

		if err != nil {
			return []content.Article{}, errors.Wrap(err, "generating get-articles template")
		}
	}

	renderData := getArticlesData{}

	var args map[string]interface{}
	renderData.Join, renderData.Where, renderData.Order, renderData.Limit, args = constructSQLQueryOptions(login, opts, dbo)

	if opts.IncludeScores {
		renderData.Columns += ", asco.score"
	}
	if opts.IncludeChanges {
		renderData.Columns += ", ac.changed_at"
	}

	buf := pool.Buffer.Get()
	defer pool.Buffer.Put(buf)

	if err := getArticlesTemplate.Execute(buf, renderData); err != nil {
		return []content.Article{}, errors.Wrap(err, "executing get-articles template")
	}

	sql := buf.String()
	var articles []content.Article

	log.Debugf("Articles SQL:\n%s\nArgs:%v\n", sql, args)

	if err := dbo.WithNamedStmt(sql, nil, func(stmt *sqlx.NamedStmt) error {
		return stmt.Select(&articles, args)
	}); err != nil {
		return []content.Article{}, errors.Wrap(err, "getting articles")
	}

	return articles, nil
}

type stateType int

const (
	readState     stateType = iota
	favoriteState stateType = iota
)

func (r articleRepo) setState(
	stateType stateType,
	state bool,
	user content.User,
	opts []content.QueryOpt,
) error {
	db, log := r.db, r.log
	if err := instantiateStateTemplates(db.SQL()); err != nil {
		return errors.WithMessage(err, "instantiating article state templates")
	}

	if err := user.Validate(); err != nil {
		return errors.WithMessage(err, "validating user")
	}

	o := content.QueryOptions{}
	o.Apply(opts)

	var tmpl *template.Template

	switch stateType {
	case readState:
		log.Infof("Setting articles read state")

		if state {
			tmpl = readStateDeleteTemplate
		} else {
			tmpl = readStateInsertTemplate
		}
	case favoriteState:
		log.Infof("Setting articles favorite state")

		if state {
			tmpl = favoriteStateInsertTemplate
		} else {
			tmpl = favoriteStateDeleteTemplate
		}
	}

	s := db.SQL()
	renderData := getArticlesData{}
	var args map[string]interface{}
	renderData.Join, renderData.Where, _, _, args = constructSQLQueryOptions(user.Login, o, db)

	if o.FavoriteOnly || o.NonFavoriteOnly {
		renderData.Join += s.Article.StateFavoriteJoin
	}
	if o.ReadOnly || o.UnreadOnly {
		renderData.Join += s.Article.StateUnreadJoin
	}

	buf := pool.Buffer.Get()
	defer pool.Buffer.Put(buf)

	if err := tmpl.Execute(buf, renderData); err != nil {
		return errors.Wrap(err, "executing article state template")
	}

	log.Debugf("Articles state SQL:\n%s\nArgs:%v\n", buf.String(), args)
	if r.trackChanges || o.IncludeChanges {
		// Select the affected rows before applying the mutation: a read or
		// favorite filter may no longer match after the state changes.
		join, where := renderData.Join, renderData.Where
		column, exists := "au.article_id", state
		if stateType == favoriteState {
			column, exists = "af.article_id", !state
			if !o.FavoriteOnly && !o.NonFavoriteOnly {
				join += s.Article.StateFavoriteJoin
			}
		} else if !o.ReadOnly && !o.UnreadOnly {
			join += s.Article.StateUnreadJoin
		}
		if where == "" {
			where = "WHERE "
		} else {
			where += " AND "
		}
		where += column + " IS "
		if exists {
			where += "NOT "
		}
		affected := "SELECT uf.user_login, a.id, :changed_at FROM articles a " + s.Article.CountUserFeedsJoin + join + where + "NULL"
		return r.applyTrackedState(affected, buf.String(), args)
	}
	if err := db.WithNamedStmt(buf.String(), nil, func(stmt *sqlx.NamedStmt) error {
		_, err := stmt.Exec(args)
		return err
	}); err != nil {
		return errors.Wrap(err, "executing article state statement")
	}

	return nil
}

// Record exactly the rows about to change, then apply the mutation in the
// same transaction. A lock retry must repeat both steps with a fresh timestamp.
func (r articleRepo) applyTrackedState(affected, mutation string, args map[string]interface{}) error {
	query := `INSERT INTO users_articles_changes (user_login, article_id, changed_at) ` + affected + `
		ON CONFLICT (user_login, article_id) DO UPDATE SET changed_at = excluded.changed_at`
	return r.db.WithTxRetry(func(tx *sqlx.Tx) error {
		args["changed_at"] = time.Now().UTC()
		if _, err := tx.NamedExec(query, args); err != nil {
			return errors.Wrap(err, "recording article state changes")
		}
		_, err := tx.NamedExec(mutation, args)
		return errors.Wrap(err, "executing article state statement")
	})
}

func constructSQLQueryOptions(
	login content.Login,
	opts content.QueryOptions,
	db *db.DB,
) (string, string, string, string, map[string]interface{}) {
	args := map[string]interface{}{}

	hasUser := login != ""

	var join string

	s := db.SQL()
	if opts.IncludeScores || opts.BeforeScore > 0 || opts.AfterScore > 0 {
		join += s.Article.GetScoreJoin
	}

	if hasUser {
		args[userLogin] = login
		if opts.UntaggedOnly {
			join += s.Article.GetUntaggedJoin
		}
	}

	whereSlice := []string{}

	if hasUser {
		if opts.UnreadOnly {
			whereSlice = append(whereSlice, "au.article_id IS NOT NULL")
		} else if opts.ReadOnly {
			whereSlice = append(whereSlice, "au.article_id IS NULL")
		}

		if opts.UntaggedOnly {
			whereSlice = append(whereSlice, "uft.feed_id IS NULL")
		}

		if opts.FavoriteOnly {
			whereSlice = append(whereSlice, "af.article_id IS NOT NULL")
		}
		if opts.NonFavoriteOnly {
			whereSlice = append(whereSlice, "af.article_id IS NULL")
		}
	}

	if opts.SearchTerm != "" {
		escape := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
		args["search_term"] = "%" + escape.Replace(strings.ToLower(opts.SearchTerm)) + "%"
		whereSlice = append(whereSlice, "(LOWER(a.title) LIKE :search_term ESCAPE '!' OR LOWER(a.description) LIKE :search_term ESCAPE '!')")
	}
	if hasUser && (opts.IncludeChanges || opts.SortField == content.SortByChange) {
		join += " LEFT JOIN users_articles_changes ac ON ac.article_id = a.id AND ac.user_login = uf.user_login "
		if !opts.ChangedAfter.IsZero() {
			whereSlice = append(whereSlice, "COALESCE(ac.changed_at, a.date) > :changed_after")
			args["changed_after"] = opts.ChangedAfter
		}
		if !opts.ChangedBefore.IsZero() {
			whereSlice = append(whereSlice, "COALESCE(ac.changed_at, a.date) < :changed_before")
			args["changed_before"] = opts.ChangedBefore
		}
	}
	if opts.CrawledAfter > 0 {
		whereSlice = append(whereSlice, "a.crawled_at > :crawled_after")
		args["crawled_after"] = opts.CrawledAfter
	}
	if opts.CrawledThrough > 0 {
		whereSlice = append(whereSlice, "a.crawled_at <= :crawled_through")
		args["crawled_through"] = opts.CrawledThrough
	}
	// An ID cursor must not replace the date window on subsequent pages.
	if opts.SortField == content.SortByID || opts.IncludeChanges {
		if opts.BeforeID > 0 {
			whereSlice = append(whereSlice, "a.id < :before_id")
			args[beforeID] = opts.BeforeID
		}
		if opts.AfterID > 0 {
			whereSlice = append(whereSlice, "a.id > :after_id")
			args[afterID] = opts.AfterID
		}
		opts.BeforeID, opts.AfterID = 0, 0
	}

	if clause := createRowValueClause(opts.BeforeID, opts.BeforeDate, opts.BeforeScore, "before", args); clause != "" {
		whereSlice = append(whereSlice, clause)
	}

	if clause := createRowValueClause(opts.AfterID, opts.AfterDate, opts.AfterScore, "after", args); clause != "" {
		whereSlice = append(whereSlice, clause)
	}

	if len(opts.IDs) > 0 {
		whereSlice = append(whereSlice, db.WhereMultipleORs("a.id", idPrefix, len(opts.IDs), true))
		for i := range opts.IDs {
			args[fmt.Sprintf("%s%d", idPrefix, i)] = opts.IDs[i]
		}
	}

	if opts.IncludeScores {
		whereSlice = append(whereSlice, "asco.score > 0")
	}

	feedIDset := make(map[content.FeedID]struct{})
	if len(opts.FeedIDs) > 0 {
		whereSlice = append(whereSlice, db.WhereMultipleORs("a.feed_id", feedIDPRefix, len(opts.FeedIDs), true))
		for i := range opts.FeedIDs {
			args[fmt.Sprintf("%s%d", feedIDPRefix, i)] = opts.FeedIDs[i]
			feedIDset[opts.FeedIDs[i]] = struct{}{}
		}
	}

	for i, f := range opts.Filters {
		if !f.Valid() {
			continue
		}

		parts := make([]string, 0, 3)
		if f.URLTerm != "" {
			sign := "LIKE"
			if f.InverseURL {
				sign = "NOT LIKE"
			}

			args[fmt.Sprintf("%s%d", filterURLPrefix, i)] = fmt.Sprintf("%%%s%%", f.URLTerm)

			parts = append(parts,
				fmt.Sprintf("LOWER(a.link) %s :%s%d", sign, filterURLPrefix, i),
			)
		}

		if f.TitleTerm != "" {
			sign := "LIKE"
			if f.InverseTitle {
				sign = "NOT LIKE"
			}

			args[fmt.Sprintf("%s%d", filterTitlePrefix, i)] = fmt.Sprintf("%%%s%%", f.TitleTerm)

			parts = append(parts,
				fmt.Sprintf("LOWER(a.title) %s :%s%d", sign, filterTitlePrefix, i),
			)
		}

		ids := f.FeedIDs
		if len(opts.FeedIDs) > 0 && len(ids) > 0 {
			ids = make([]content.FeedID, 0, len(opts.FeedIDs))
			for _, id := range f.FeedIDs {
				if _, ok := feedIDset[id]; ok {
					ids = append(ids, id)
				}
			}

			if len(ids) == 0 {
				continue
			}
		}

		if len(ids) > 0 {
			parts = append(parts,
				db.WhereMultipleORs(
					"a.feed_id",
					fmt.Sprintf("%s%dx", filterIDPrefix, i),
					len(ids),
					!f.InverseFeeds,
				),
			)

			for j := range ids {
				args[fmt.Sprintf("%s%dx%d", filterIDPrefix, i, j)] = ids[j]
			}
		}

		whereSlice = append(whereSlice, "NOT ("+strings.Join(parts, " AND ")+")")
	}

	var where string
	if len(whereSlice) > 0 {
		where = "WHERE " + strings.Join(whereSlice, " AND ")
	}

	sortingField := opts.SortField
	sortingOrder := opts.SortOrder

	fields := []string{}

	if opts.IncludeScores && opts.HighScoredFirst {
		field := "asco.score"
		if sortingOrder == content.DescendingOrder {
			field += " DESC"
		}
		fields = append(fields, field)
	}

	if hasUser {
		if opts.UnreadFirst {
			fields = append(fields, "read")
		}
	}

	switch sortingField {
	case content.SortByID:
		fields = append(fields, "a.id")
	case content.SortByDate:
		fields = append(fields, "a.date")
	case content.SortByCrawl:
		fields = append(fields, "a.crawled_at")
	case content.SortByChange:
		fields = append(fields, "COALESCE(ac.changed_at, a.date)")
	case content.SortByTitle:
		fields = append(fields, "a.title")
	case content.SortByStatus:
		fields = append(fields, "CASE WHEN au.article_id IS NULL THEN 0 ELSE 1 END")
	}

	var order string
	if len(fields) > 0 {
		order = " ORDER BY " + strings.Join(fields, ", ")

		if sortingOrder == content.DescendingOrder {
			order += " DESC"
		}
		if opts.IncludeChanges && sortingField != content.SortByID {
			order += ", a.id"
			if sortingOrder == content.DescendingOrder {
				order += " DESC"
			}
		}
	}

	var paging string
	if opts.Limit > 0 {
		if opts.Offset > 0 {
			paging = " LIMIT :limit OFFSET :offset"
			args[limit] = opts.Limit
			args[offset] = opts.Offset
		} else {
			paging = " LIMIT :limit"
			args[limit] = opts.Limit
		}
	}

	return join, where, order, paging, args
}

func updateArticle(a content.Article, tx *sqlx.Tx, db *db.DB, log log.Log) (content.Article, error) {
	if err := a.Validate(); err != nil && a.ID != 0 {
		return content.Article{}, errors.WithMessage(err, "validating article")
	}

	log.Infof("Updating article %s\n", a)

	s := db.SQL()

	err := db.WithNamedStmt(s.Article.Update, tx, func(stmt *sqlx.NamedStmt) error {
		res, err := stmt.Exec(a)
		if err != nil {
			return errors.Wrap(err, "executing article update statement")
		}

		if num, err := res.RowsAffected(); err != nil && err == sql.ErrNoRows || num == 0 {
			log.Infof("Creating article %s\n", a)

			a.CrawledAt = time.Now().UnixNano() / 1000
			id, err := db.CreateWithID(tx, s.Article.Create, a)

			if err != nil {
				return errors.Wrap(err, "creating article")
			}

			a.ID = content.ArticleID(id)
			a.IsNew = true
		}

		return nil
	})

	return a, err
}

func instantiateStateTemplates(s db.SqlStmts) error {
	var err error
	if readStateInsertTemplate == nil {
		readStateInsertTemplate, err = template.New("read-state-insert-sql").
			Parse(s.Article.ReadStateInsertTemplate)

		if err != nil {
			return errors.Wrap(err, "generating read-state-insert template")
		}
	}

	if readStateDeleteTemplate == nil {
		readStateDeleteTemplate, err = template.New("read-state-delete-sql").
			Parse(s.Article.ReadStateDeleteTemplate)

		if err != nil {
			return errors.Wrap(err, "generating read-state-delete template")
		}
	}

	if favoriteStateInsertTemplate == nil {
		favoriteStateInsertTemplate, err = template.New("favorite-state-insert-sql").
			Parse(s.Article.FavoriteStateInsertTemplate)

		if err != nil {
			return errors.Wrap(err, "generating favorite-state-insert template")
		}
	}

	if favoriteStateDeleteTemplate == nil {
		favoriteStateDeleteTemplate, err = template.New("favorite-state-delete-sql").
			Parse(s.Article.FavoriteStateDeleteTemplate)

		if err != nil {
			return errors.Wrap(err, "generating favorite-state-delete template")
		}
	}

	return nil
}

func createRowValueClause(id content.ArticleID, date time.Time, score int64, prefix string, args map[string]interface{}) string {
	op := "<"
	if prefix == "after" {
		op = ">"
	}

	if id > 0 && !date.IsZero() && score > 0 {
		args[prefix+"_id"] = id
		args[prefix+"_date"] = date
		args[prefix+"_score"] = score

		return fmt.Sprintf("(a.id, a.date, asco.score) %s (:%s_id, :%s_date, :%s_score)", op, prefix, prefix, prefix)
	}

	if id > 0 && !date.IsZero() {
		args[prefix+"_id"] = id
		args[prefix+"_date"] = date

		return fmt.Sprintf("(a.id, a.date) %s (:%s_id, :%s_date)", op, prefix, prefix)
	}

	if id > 0 && score > 0 {
		args[prefix+"_id"] = id
		args[prefix+"_score"] = score

		return fmt.Sprintf("(a.id.date, asco.score) %s (:%s_id, :%s_score)", op, prefix, prefix)
	}

	if !date.IsZero() && score > 0 {
		args[prefix+"_date"] = date
		args[prefix+"_score"] = score

		return fmt.Sprintf("(a.date, asco.score) %s (:%s_date, :%s_score)", op, prefix, prefix)
	}

	if id > 0 {
		args[prefix+"_id"] = id

		return fmt.Sprintf("a.id %s :%s_id", op, prefix)
	}

	if !date.IsZero() {
		args[prefix+"_date"] = date

		return fmt.Sprintf("a.date %s :%s_date", op, prefix)
	}

	if score > 0 {
		args[prefix+"_score"] = score

		return fmt.Sprintf("asco.score %s :%s_score", op, prefix)
	}

	return ""
}
