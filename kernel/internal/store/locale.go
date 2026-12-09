package store

import (
	"context"
	"strconv"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/pg"
)

// UserLocale is a person's own language and time zone (contract 0125 §2); "" follows the business.
type UserLocale struct {
	Language string `json:"language"`
	Timezone string `json:"timezone"`
}

// LoadUserLocale returns userID's saved language and time zone, and whether they ever saved one.
func LoadUserLocale(ctx context.Context, q pg.Querier, userID int64) (UserLocale, bool, error) {
	res, err := q.Query(ctx, "select coalesce(language, ''), coalesce(timezone, '') from rk_user_locale where user_id = $1", userID)
	if err != nil || len(res.Rows) == 0 {
		return UserLocale{}, false, err
	}
	return UserLocale{Language: str(res.Rows[0][0]), Timezone: str(res.Rows[0][1])}, true, nil
}

// SaveUserLocale keeps userID's language and time zone ("" = follow the business for that one).
func SaveUserLocale(ctx context.Context, q pg.Querier, userID int64, l UserLocale) error {
	_, err := q.Exec(ctx, `insert into rk_user_locale (user_id, language, timezone, updated_at) values ($1, nullif($2, ''), nullif($3, ''), now())
		on conflict (user_id) do update set language = excluded.language, timezone = excluded.timezone, updated_at = now()`, userID, l.Language, l.Timezone)
	return err
}

// DeleteUserLocale forgets userID's choice, so the business's language and time zone apply again.
func DeleteUserLocale(ctx context.Context, q pg.Querier, userID int64) error {
	_, err := q.Exec(ctx, "delete from rk_user_locale where user_id = $1", userID)
	return err
}

// UserLocales returns the saved choices of the given people (those without one are absent).
func UserLocales(ctx context.Context, q pg.Querier, ids []int64) (map[int64]UserLocale, error) {
	out := map[int64]UserLocale{}
	if len(ids) == 0 {
		return out, nil
	}
	list := make(pg.Array, len(ids))
	for i, id := range ids {
		list[i] = strconv.FormatInt(id, 10)
	}
	res, err := q.Query(ctx, "select user_id, coalesce(language, ''), coalesce(timezone, '') from rk_user_locale where user_id::text = any($1)", list)
	if err != nil {
		return nil, err
	}
	for _, r := range res.Rows {
		id, _ := r[0].(int64)
		out[id] = UserLocale{Language: str(r[1]), Timezone: str(r[2])}
	}
	return out, nil
}

// UserLocalesByEmail returns the saved choices of the people with the given addresses, by lower-case address.
func UserLocalesByEmail(ctx context.Context, q pg.Querier, emails []string) (map[string]UserLocale, error) {
	out := map[string]UserLocale{}
	if len(emails) == 0 {
		return out, nil
	}
	list := make(pg.Array, len(emails))
	for i, e := range emails {
		list[i] = strings.ToLower(e)
	}
	res, err := q.Query(ctx, `select lower(u.email), coalesce(l.language, ''), coalesce(l.timezone, '') from rk_user_locale l
		join rk_users u on u.id = l.user_id where lower(u.email) = any($1)`, list)
	if err != nil {
		return nil, err
	}
	for _, r := range res.Rows {
		out[str(r[0])] = UserLocale{Language: str(r[1]), Timezone: str(r[2])}
	}
	return out, nil
}
