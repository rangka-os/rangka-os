package pg

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// OpenSibling opens a pool of at most size connections to database name on the same server, with the same role,
// password and settings as p (contract 0160 §4: an organisation's database).
func (p *Pool) OpenSibling(ctx context.Context, name string, size int) (*Pool, error) {
	cfg := p.p.Config().Copy()
	cfg.ConnConfig.Database = name
	if size <= 0 {
		size = 2
	}
	cfg.MaxConns = int32(size)
	cfg.MinConns = 0
	pool := &Pool{}
	cfg.PrepareConn = pool.prepareConn
	cfg.BeforeClose = func(c *pgx.Conn) { pool.orgs.Delete(c) }
	pp, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, wrapErr(err)
	}
	if err := pp.Ping(ctx); err != nil {
		pp.Close()
		return nil, wrapErr(err)
	}
	pool.p = pp
	return pool, nil
}

// ConnInfo is the server address, database, role and password p connects with.
func (p *Pool) ConnInfo() (host string, port uint16, database, user, password string) {
	c := p.p.Config().ConnConfig
	return c.Host, c.Port, c.Database, c.User, c.Password
}
