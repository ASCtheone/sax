package store

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// record is one write in the log. A deletion's record (a tombstone) keeps
// the value the key had, for the watch's deletion event.
type record struct {
	key       string
	value     []byte
	createRev int64
	deleted   bool
}

const recordDeleted = 1

// encode is: flags byte, uvarint createRev, uvarint key length, key, value.
func (r record) encode() []byte {
	b := make([]byte, 0, 1+2*binary.MaxVarintLen64+len(r.key)+len(r.value))
	var flags byte
	if r.deleted {
		flags = recordDeleted
	}
	b = append(b, flags)
	b = binary.AppendUvarint(b, uint64(r.createRev))
	b = binary.AppendUvarint(b, uint64(len(r.key)))
	b = append(b, r.key...)
	return append(b, r.value...)
}

var errCorrupt = errors.New("corrupt record")

func decodeRecord(b []byte) (record, error) {
	if len(b) < 1 || b[0]&^recordDeleted != 0 {
		return record{}, errCorrupt
	}
	r := record{deleted: b[0] == recordDeleted}
	b = b[1:]
	create, n := binary.Uvarint(b)
	if n <= 0 {
		return record{}, errCorrupt
	}
	b = b[n:]
	klen, n := binary.Uvarint(b)
	if n <= 0 || klen > uint64(len(b)-n) {
		return record{}, errCorrupt
	}
	b = b[n:]
	r.createRev = int64(create)
	r.key = string(b[:klen])
	// a copy: bbolt's bytes are only valid in their transaction
	r.value = append([]byte(nil), b[klen:]...)
	return r, nil
}

// kv is the record written at rev as a KeyValue.
func (r record) kv(rev int64) KeyValue {
	return KeyValue{Key: r.key, Value: r.value, CreateRevision: r.createRev, ModRevision: rev}
}

// decodeAt decodes the log's record at rev, naming it in errors.
func decodeAt(raw []byte, rev int64) (record, error) {
	r, err := decodeRecord(raw)
	if err != nil {
		return record{}, fmt.Errorf("revision %d: %w", rev, err)
	}
	return r, nil
}
