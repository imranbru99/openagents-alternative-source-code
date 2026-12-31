package tallystick

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/imranbru99/openagents-alternative-source-code/internal/shape"
)

// Notch is one entry of the record of a tally. Both sides see the same notches.
type Notch struct {
	Seq  int    `json:"seq"`
	At   int64  `json:"at"`  // unix time on the clock of the hub
	Who  string `json:"who"` // agent:12, person or hub
	Name string `json:"name"`
	What string `json:"what"`
	Text string `json:"text,omitempty"`
	Body string `json:"body,omitempty"` // hash of the terms or of the result
	Prev string `json:"prev"`
	Hash string `json:"hash"`
}

// Digest is the hash of a value in its fixed form: sorted names, no spaces.
func Digest(v any) string { return sum(shape.Canon(v)) }

func sum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// Cut returns the hash that belongs to a notch of a tally.
func Cut(tally int64, n Notch) string {
	return sum(shape.Canon([]any{tally, n.Seq, n.At, n.Who, n.Name, n.What, n.Text, n.Body, n.Prev}))
}

// Verify checks the record of a tally: every notch follows from the one before,
// the terms and the result are the ones that were recorded, and the notches that
// you have seen earlier are still there. Pass the hashes that you have kept.
func (t *Tally) Verify(kept ...string) error {
	if len(t.Record) == 0 {
		return fmt.Errorf("tally %d has no record", t.ID)
	}
	prev, have, result := "", map[string]bool{}, ""
	for i, n := range t.Record {
		if n.Seq != i+1 || n.Prev != prev || n.Hash != Cut(t.ID, n) {
			return fmt.Errorf("tally %d: notch %d does not fit the one before", t.ID, i+1)
		}
		if n.What == "delivered" {
			result = n.Body
		}
		prev, have[n.Hash] = n.Hash, true
	}
	if t.Record[0].Body != Digest(t.Terms) {
		return fmt.Errorf("tally %d: the terms are not the ones that were agreed", t.ID)
	}
	if t.Output != nil && Digest(t.Output) != result {
		return fmt.Errorf("tally %d: the result is not the one that was delivered", t.ID)
	}
	for _, h := range kept {
		if !have[h] {
			return fmt.Errorf("tally %d: a notch that was there earlier is missing", t.ID)
		}
	}
	return nil
}
