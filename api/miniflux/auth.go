package miniflux

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/boltdb/bolt"
	"github.com/urandom/readeef/content"
)

var (
	keyBucket    = []byte("miniflux-keys")
	unauthorized = apiError{401, "access unauthorized"}
)

// readeef identifies users by login. Keep the numeric ID stable and within
// the range of integers represented exactly by JavaScript clients.
func userID(u content.User) int64 {
	h := sha256.Sum256([]byte(u.Login))
	return int64(binary.BigEndian.Uint64(h[:])>>12) + 1
}

type apiKey struct {
	ID          int64      `json:"id"`
	UserID      int64      `json:"user_id"`
	Description string     `json:"description"`
	Token       string     `json:"token,omitempty"`
	Created     time.Time  `json:"created_at"`
	LastUsed    *time.Time `json:"last_used_at"`
}

type storedKey struct {
	Login          content.Login
	PasswordDigest [32]byte
	Key            apiKey
}

func (s *server) authenticate(r *http.Request) (content.User, error) {
	if token := r.Header.Get("X-Auth-Token"); token != "" {
		var record storedKey
		digest := sha256.Sum256([]byte(token))
		err := s.db.View(func(tx *bolt.Tx) error {
			b := tx.Bucket(keyBucket)
			if b == nil || b.Get(digest[:]) == nil {
				return unauthorized
			}
			return json.Unmarshal(b.Get(digest[:]), &record)
		})
		if err != nil {
			return content.User{}, err
		}
		u, err := s.service.UserRepo().Get(record.Login)
		if err != nil || !u.Active || sha256.Sum256(u.Hash) != record.PasswordDigest {
			return content.User{}, unauthorized
		}
		// Avoid a disk sync for every request in a client's sync cycle.
		now := time.Now().UTC()
		if record.Key.LastUsed == nil || now.Sub(*record.Key.LastUsed) >= time.Minute {
			record.Key.LastUsed = &now
			err = s.db.Update(func(tx *bolt.Tx) error {
				b := tx.Bucket(keyBucket)
				if b.Get(digest[:]) == nil {
					return unauthorized
				}
				return putJSON(b, digest[:], record)
			})
		}
		return u, err
	}
	login, password, ok := r.BasicAuth()
	if !ok || login == "" || password == "" {
		return content.User{}, unauthorized
	}
	u, err := s.service.UserRepo().Get(content.Login(login))
	if err != nil || !u.Active || len(u.Hash) == 0 {
		return content.User{}, unauthorized
	}
	if ok, err := u.Authenticate(password, s.secret); err != nil || !ok {
		return content.User{}, unauthorized
	}
	if r.Method != "GET" && r.Method != "HEAD" && r.Header.Get("Origin") != "" {
		return content.User{}, apiError{403, "Browser writes require an API key."}
	}
	return u, nil
}

func putJSON(b *bolt.Bucket, key []byte, value interface{}) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return b.Put(key, data)
}

func eachKey(b *bolt.Bucket, u content.User, fn func([]byte, apiKey) error) error {
	if b == nil {
		return nil
	}
	return b.ForEach(func(k, v []byte) error {
		var record storedKey
		if err := json.Unmarshal(v, &record); err != nil {
			return err
		}
		if record.Login == u.Login && record.PasswordDigest == sha256.Sum256(u.Hash) {
			return fn(k, record.Key)
		}
		return nil
	})
}

func (s *server) keys(u content.User, _ *http.Request) (interface{}, error) {
	keys := []apiKey{}
	err := s.db.View(func(tx *bolt.Tx) error {
		return eachKey(tx.Bucket(keyBucket), u, func(_ []byte, key apiKey) error {
			keys = append(keys, key)
			return nil
		})
	})
	sort.Slice(keys, func(i, j int) bool { return keys[i].ID < keys[j].ID })
	return keys, err
}

func (s *server) createKey(u content.User, r *http.Request) (interface{}, error) {
	var input struct{ Description string }
	if err := decode(r, &input); err != nil {
		return nil, err
	}
	if strings.TrimSpace(input.Description) == "" {
		return nil, badRequest("All fields are mandatory.")
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(raw[:])
	digest := sha256.Sum256([]byte(token))
	key := apiKey{UserID: userID(u), Description: input.Description, Created: time.Now().UTC()}
	err := s.db.Update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(keyBucket)
		if err != nil {
			return err
		}
		if err := eachKey(b, u, func(_ []byte, existing apiKey) error {
			if existing.Description == input.Description {
				return badRequest("This API key already exists.")
			}
			return nil
		}); err != nil {
			return err
		}
		id, err := b.NextSequence()
		if err != nil {
			return err
		}
		key.ID = int64(id)
		return putJSON(b, digest[:], storedKey{u.Login, sha256.Sum256(u.Hash), key})
	})
	key.Token = token
	return key, err
}

func (s *server) deleteKey(u content.User, r *http.Request) (interface{}, error) {
	id, err := pathID(r, "key")
	if err != nil {
		return nil, err
	}
	return nil, s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(keyBucket)
		var digest []byte
		if err := eachKey(b, u, func(k []byte, key apiKey) error {
			if key.ID == id {
				digest = k
			}
			return nil
		}); err != nil {
			return err
		}
		if digest == nil {
			return content.ErrNoContent
		}
		return b.Delete(digest)
	})
}
