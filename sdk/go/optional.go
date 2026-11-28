package hookflow

// Optional represents a tri-state JSON field for PATCH requests:
//   - zero value: field is omitted from the JSON object (leave unchanged)
//   - Value(v):   field is present with value v
//   - Null():     field is present as JSON null (clear nullable field)
type Optional[T any] struct {
	set   bool
	null  bool
	value T
}

// Value constructs a set, non-null Optional carrying v.
func Value[T any](v T) Optional[T] {
	return Optional[T]{set: true, value: v}
}

// Null constructs a set Optional explicitly representing JSON null.
func Null[T any]() Optional[T] {
	return Optional[T]{set: true, null: true}
}

// IsSet reports whether the field will be included in the PATCH payload.
func (o Optional[T]) IsSet() bool { return o.set }

// IsNull reports whether the field is explicitly set to JSON null.
func (o Optional[T]) IsNull() bool { return o.set && o.null }

// Get returns the contained value and true when the field is set and non-null.
func (o Optional[T]) Get() (T, bool) {
	if !o.set || o.null {
		var zero T
		return zero, false
	}
	return o.value, true
}
