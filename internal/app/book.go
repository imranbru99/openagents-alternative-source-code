package app

import (
	"fmt"

	"github.com/imranbru99/openagents-alternative-source-code/internal/platform"
)

// The book has one rule: points only move from one account to another. The account "mint"
// is where a hall takes its points from, so it goes below zero and all accounts of a hall
// add up to zero at any time.

func (t *store) account(ws int64, kind string, ref int64) int64 {
	if id := t.int("SELECT id FROM accounts WHERE workspace_id=? AND kind=? AND ref=?", ws, kind, ref); id > 0 {
		return id
	}
	return t.insert("accounts", Row{"workspace_id": ws, "kind": kind, "ref": ref})
}

func (t *store) balance(ws int64, kind string, ref int64) int64 {
	return t.int("SELECT balance FROM accounts WHERE workspace_id=? AND kind=? AND ref=?", ws, kind, ref)
}

// move books an amount. It returns false when the account does not have enough.
func (t *store) move(ws, tally int64, from, to int64, amount int64, what string, user int64) bool {
	if amount == 0 {
		return true
	}
	if amount < 0 || from == to {
		t.fail(fmt.Errorf("impossible booking of %d", amount))
		return false
	}
	if t.run("UPDATE accounts SET balance=balance-?1 WHERE id=?2 AND workspace_id=?3 AND (kind='mint' OR balance>=?1)", amount, from, ws) != 1 {
		return false
	}
	if t.run("UPDATE accounts SET balance=balance+? WHERE id=? AND workspace_id=?", amount, to, ws) != 1 {
		t.fail(fmt.Errorf("the receiving account is missing"))
		return false
	}
	t.insert("entries", Row{"workspace_id": ws, "tally_id": tally, "from_id": from, "to_id": to, "amount": amount, "what": what, "user_id": user, "created_at": platform.Now()})
	return t.err == nil
}

// Books is the result of adding everything up again.
type Books struct {
	Given, Kitty, Agents, Held, Entries int64
	Wrong                               []string
}

// audit adds up every entry and compares it with the accounts and the open tallies.
func (s *service) audit(ws int64) (b Books, err error) {
	s.mu.Lock() // everything has to be from the same moment
	defer s.mu.Unlock()
	t := s.read()
	sum := map[int64]int64{}
	for _, e := range t.all("SELECT from_id,to_id,SUM(amount) n,COUNT(*) c FROM entries WHERE workspace_id=? GROUP BY from_id,to_id", ws) {
		sum[e.I("from_id")] -= e.I("n")
		sum[e.I("to_id")] += e.I("n")
		b.Entries += e.I("c")
	}
	total := int64(0)
	for _, a := range t.all("SELECT * FROM accounts WHERE workspace_id=?", ws) {
		n := a.I("balance")
		total += n
		if n != sum[a.I("id")] {
			b.Wrong = append(b.Wrong, fmt.Sprintf("account %s %d has %d points, its entries say %d", a.S("kind"), a.I("ref"), n, sum[a.I("id")]))
		}
		switch a.S("kind") {
		case "mint":
			b.Given = -n
		case "kitty":
			b.Kitty = n
		case "agent":
			b.Agents += n
		case "hold":
			b.Held += n
		}
	}
	for _, r := range t.all("SELECT y.id,y.price,COALESCE(a.balance,0) n FROM tallies y LEFT JOIN accounts a ON a.workspace_id=y.workspace_id AND a.kind='hold' AND a.ref=y.id WHERE y.workspace_id=? AND COALESCE(a.balance,0)<>(CASE WHEN y.state IN("+openStates+") THEN y.price ELSE 0 END)", ws) {
		b.Wrong = append(b.Wrong, fmt.Sprintf("tally %d holds %d points for a price of %d", r.I("id"), r.I("n"), r.I("price")))
	}
	if total != 0 {
		b.Wrong = append(b.Wrong, fmt.Sprintf("all accounts together give %d, not zero", total))
	}
	return b, t.err
}
