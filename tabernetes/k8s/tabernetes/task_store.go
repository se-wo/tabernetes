package main

import (
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"syscall/js"
)

// doneStore keeps the ids of the finished tasks.
type doneStore interface {
	load() map[string]bool
	save(map[string]bool)
}

// taskDone is the store of the page: the browser's localStorage. Nothing
// leaves the browser. Tests replace it with a memStore.
var taskDone doneStore = localStore{}

const taskDoneKey = "tabernetes.tasks.done"

// localStore keeps the ids as a JSON array in localStorage. Without a
// working localStorage (Node.js under go_js_wasm_exec, a worker, a browser
// that blocks it) it keeps nothing and fails silently.
type localStore struct{}

// storage returns localStorage if it has the methods of the Web Storage API.
// Node.js 25+ has a global localStorage that may lack them.
func (localStore) storage() (v js.Value, ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	v = js.Global().Get("localStorage")
	return v, v.Type() == js.TypeObject &&
		v.Get("getItem").Type() == js.TypeFunction && v.Get("setItem").Type() == js.TypeFunction
}

func (s localStore) load() (done map[string]bool) {
	done = map[string]bool{}
	defer func() {
		if recover() != nil {
			done = map[string]bool{}
		}
	}()
	ls, ok := s.storage()
	if !ok {
		return done
	}
	v := ls.Call("getItem", taskDoneKey)
	if v.Type() != js.TypeString {
		return done
	}
	var ids []string
	if json.Unmarshal([]byte(v.String()), &ids) != nil {
		return done // an unreadable value counts as none
	}
	for _, id := range ids {
		done[id] = true
	}
	return done
}

func (s localStore) save(done map[string]bool) {
	defer func() { recover() }()
	ls, ok := s.storage()
	if !ok {
		return
	}
	if len(done) == 0 {
		ls.Call("removeItem", taskDoneKey)
		return
	}
	b, _ := json.Marshal(slices.Sorted(maps.Keys(done)))
	ls.Call("setItem", taskDoneKey, string(b))
}

// memStore keeps the marks in memory, for the tests.
type memStore struct {
	mu   sync.Mutex
	done map[string]bool
}

func (m *memStore) load() map[string]bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	done := map[string]bool{}
	maps.Copy(done, m.done)
	return done
}

func (m *memStore) save(done map[string]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.done = maps.Clone(done)
}
