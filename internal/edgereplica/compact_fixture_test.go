package edgereplica

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

func longDomain() string {
	return strings.Repeat("a", 59) + "." + strings.Repeat("b", 59) + "." + strings.Repeat("c", 59) + ".test"
}

// Matches the native fixture's row distribution and long names without a DB.
// Counts include three structural rows in addition to its 99,840 data records.
func aliasHeavyFixture(t testing.TB) fixture {
	f := newFixture(t)
	f.p.Domains[0].Name = longDomain()
	f.p.AliasDomains = []AliasDomain{}
	f.p.SendAs = []SendAs{}
	f.p.Mailboxes = make([]Mailbox, 20000)
	hash := "{SSHA256}" + base64.StdEncoding.EncodeToString(make([]byte, 36))
	for i := range f.p.Mailboxes {
		f.p.Mailboxes[i] = Mailbox{int64(i + 1), 1, fmt.Sprintf("u%s%05d", strings.Repeat("x", 55), i+1), 1, hash, true, true, true, "active"}
	}
	f.p.Aliases = make([]Alias, 19960)
	for i := range f.p.Aliases {
		local := fmt.Sprintf("a%s%05d", strings.Repeat("x", 55), i+1)
		f.p.Aliases[i] = Alias{int64(i + 1), 1, &local, true, []int64{1, 2, 3}}
	}
	return f
}

// A bounded admitted shape whose uniqueness keys used to expand two long
// domain names into a new string for each grant, despite numeric wire references.
func sendAsHeavyFixture(t testing.TB) fixture {
	f := newFixture(t)
	f.p.Domains[0].Name = longDomain()
	f.p.Mailboxes = f.p.Mailboxes[:1]
	f.p.Mailboxes[0].LocalPart = strings.Repeat("m", 64)
	f.p.Aliases = []Alias{}
	f.p.AliasDomains = []AliasDomain{}
	f.p.SendAs = make([]SendAs, 49990)
	for i := range f.p.SendAs {
		local := fmt.Sprintf("s%063d", i)
		f.p.SendAs[i] = SendAs{int64(i + 1), 1, 1, &local, true}
	}
	return f
}
