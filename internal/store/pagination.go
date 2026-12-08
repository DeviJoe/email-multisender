package store

import "math"

const PageSize = 50

type IDPage struct {
	Cursor   int64
	Previous bool
}

// Descending returns the boundary for lists normally ordered by newest ID.
func (p IDPage) Descending() (int64, string, string) {
	if p.Previous && p.Cursor > 0 {
		return p.Cursor, " > ", " ASC "
	}
	if p.Cursor == 0 {
		p.Cursor = math.MaxInt64
	}
	return p.Cursor, " < ", " DESC "
}
