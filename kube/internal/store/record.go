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

// header splits an encoded record: its flags, createRev, key and value
// (b's own bytes).
func header(b []byte) (flags byte, create uint64, key, value []byte, err error) {
	if len(b) < 1 || b[0]&^recordDeleted != 0 {
		return 0, 0, nil, nil, errCorrupt
	}
	flags, b = b[0], b[1:]
	create, n := binary.Uvarint(b)
	if n <= 0 {
		return 0, 0, nil, nil, errCorrupt
	}
	b = b[n:]
	klen, n := binary.Uvarint(b)
	if n <= 0 || klen > uint64(len(b)-n) {
		return 0, 0, nil, nil, errCorrupt
	}
	b = b[n:]
	return flags, create, b[:klen], b[klen:], nil
}

// recordKey is an encoded record's key, without decoding (or copying)
// the rest.
func recordKey(b []byte) ([]byte, error) {
	_, _, key, _, err := header(b)
	return key, err
}

func decodeRecord(b []byte) (record, error) {
	flags, create, key, value, err := header(b)
	if err != nil {
		return record{}, err
	}
	// copies: bbolt's bytes are only valid in their transaction
	return record{key: string(key), value: append([]byte(nil), value...),
		createRev: int64(create), deleted: flags == recordDeleted}, nil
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
