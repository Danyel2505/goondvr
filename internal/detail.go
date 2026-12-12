package internal

import "errors"

type detailErr struct {
	err    error
	detail string
}

func (e *detailErr) Error() string { return e.err.Error() + " (" + e.detail + ")" }
func (e *detailErr) Unwrap() error { return e.err }

// WithDetail is err plus a short text about what the site really answered, for the log to show
// when somebody wants to know why a channel counts as private or offline. errors.Is still sees err.
func WithDetail(err error, detail string) error {
	if detail == "" {
		return err
	}
	return &detailErr{err, detail}
}

// Detail is the text given to WithDetail ("" if there is none).
func Detail(err error) string {
	var d *detailErr
	if errors.As(err, &d) {
		return d.detail
	}
	return ""
}
