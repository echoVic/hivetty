package remote

import "sync"

// memorySecrets 是测试用的 secretStore。
type memorySecrets struct {
	mu sync.Mutex
	m  map[string]string
}

func newMemorySecrets() *memorySecrets { return &memorySecrets{m: map[string]string{}} }

func (s *memorySecrets) Get(account string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[account]
	if !ok {
		return "", errNoSecret
	}
	return v, nil
}

func (s *memorySecrets) Set(account, secret string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[account] = secret
	return nil
}

func (s *memorySecrets) Delete(account string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, account)
	return nil
}

func (s *memorySecrets) get(account string) string {
	v, _ := s.Get(account)
	return v
}
