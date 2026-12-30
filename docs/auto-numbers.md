# Auto-numbers

Tick **Auto-number** on a number field (`"autoNumber": true`) and the server
gives every new record the next integer: order 1, 2, 3.

- **Start:** the field's `min` when set (for example 1000), otherwise 1.
- **Atomic:** the number is reserved in the same transaction as the insert. A
  failed or rolled back create does not use one up.
- **Never reused:** deleting or truncating records leaves gaps.
- **Server only:** the record API and `record.Set()` cannot write or change it.
  To import existing invoices from Go use `record.SetRaw("number", 100)`; the
  counter moves past it. CSV/JSON import and other `Set` based paths assign new
  numbers.
- **Existing collections:** turning it on continues after the highest value.
  Old rows are not renumbered.
- **Raw SQL inserts** are not numbered.
- `max` stops the sequence with a validation error.

Add a unique index on the field if anything besides the server writes to it.
Numbers are per field and per server; two instances numbering independently
will produce the same numbers.
