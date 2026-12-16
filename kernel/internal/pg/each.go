package pg

import "context"

// Each runs one statement in the transaction, calls head once with the result's column names and then fn with every
// row as it is read, without buffering the result (a background report streams a million rows this way, contract 0154
// §1). The values are normalized as Query's. An error from head or fn stops the read and is returned as it is.
func (t *Tx) Each(ctx context.Context, sql string, args []any, head func(cols []string) error, fn func(row []any) error) error {
	if t.done {
		return errTxDone
	}
	args, err := encodeArgs(args)
	if err != nil {
		return err
	}
	rows, err := t.tx.Query(ctx, sql, args...)
	if err != nil {
		return t.note(wrapErr(err))
	}
	defer rows.Close()
	fds := rows.FieldDescriptions()
	cols, oids := make([]string, len(fds)), make([]uint32, len(fds))
	for i, fd := range fds {
		cols[i], oids[i] = fd.Name, fd.DataTypeOID
	}
	if err := head(cols); err != nil {
		return err
	}
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return t.note(wrapErr(err))
		}
		for i, v := range vals {
			vals[i] = normalize(oids[i], v)
		}
		if err := fn(vals); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return t.note(wrapErr(err))
	}
	return nil
}
