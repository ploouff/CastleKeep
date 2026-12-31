package nodes

// Solana's stand-in chain (nodes/sol_sim.go) in the chains program: kept in a
// file between runs, and answering on a port of its own like the other nodes.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sort"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
	"castlekeep-console/store"
)

// solDoneMost is how many finished transactions the file keeps.
const solDoneMost = 5000

type SolLocal struct {
	Sim *SolSim
	url string
}

func StartSolLocal(file string, port int) (*SolLocal, error) {
	s := NewSolSim()
	data, err := os.ReadFile(file)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		old := &SolSim{}
		if json.Unmarshal(data, old) != nil || len(old.Blocks) == 0 || old.Accts == nil {
			return nil, fmt.Errorf("%s is damaged", file)
		}
		if old.Done == nil {
			old.Done = map[string]simDone{}
		}
		s = old
	}
	s.save = func(s *SolSim) error {
		if len(s.Done) > solDoneMost*5/4 {
			var ids []string
			for id := range s.Done {
				ids = append(ids, id)
			}
			sort.Slice(ids, func(i, j int) bool { return s.Done[ids[i]].Slot > s.Done[ids[j]].Slot })
			for _, id := range ids[solDoneMost:] {
				delete(s.Done, id)
			}
		}
		b, err := json.Marshal(s)
		if err != nil {
			return err
		}
		return store.WriteFile(file, b)
	}
	if err := s.keep(); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, err
	}
	go http.Serve(ln, door.OwnPages(s)) // door/pages.go
	return &SolLocal{s, "http://" + ln.Addr().String()}, nil
}

func (l *SolLocal) Status(delay int64) ChainStatus {
	ep := SolEndpoint(l.url, delay)
	return ChainStatus{ID: basics.SolID, RPC: l.url, Progress: "Ready", Ready: true, Eth: &ep}
}

// SolEndpoint is how the other programs reach a stand-in chain.
func SolEndpoint(url string, delay int64) EthEndpoint {
	return EthEndpoint{URL: url, Contract: SolSimProgram.String(), USDContract: SolSimDollars.String(), Client: "solana", ChainID: "0", ExitDelay: delay, SignLocally: true}
}
