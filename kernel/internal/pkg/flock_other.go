//go:build !unix

package pkg

// Windows hosts are dev-only (desktop and local development); production caches run on unix with flock.

// oNoFollow is 0 where the OS has no O_NOFOLLOW; the cache still Lstats every path it trusts.
const oNoFollow = 0

// lockFile is a no-op here: extraction stays correct without it (every copy is verified and renamed into place),
// only two concurrent repairs of a broken unit can race.
func lockFile(string) (func(), error) { return func() {}, nil }
