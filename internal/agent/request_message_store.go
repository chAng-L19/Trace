package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
)

// Model requests repeat prior conversation messages. Store each message once per
// Run and keep only ordered content hashes in later request snapshots. This is
// private request history, not a user artifact and never enters artifact GC.
func (s *Store) externalizeRequestMessages(snap Snapshot) (Snapshot, error) {
	if len(snap.Requests) == 0 {
		return snap, nil
	}
	snap.Requests = append([]ModelRequest(nil), snap.Requests...)
	// A message ID can have different projections. It selects a candidate,
	// never a digest. The first use in every save still checks the CAS file.
	type savedMessage struct {
		message *Message
		hash    string
	}
	saved := make(map[string]savedMessage)
	for i := range snap.Requests {
		request := &snap.Requests[i]
		if request.Messages == nil {
			continue
		}
		refs := make([]string, len(request.Messages))
		for j := range request.Messages {
			message := &request.Messages[j]
			if prior, ok := saved[message.ID]; ok && reflect.DeepEqual(prior.message, message) {
				refs[j] = prior.hash
				continue
			}
			raw, err := json.Marshal(message)
			if err != nil {
				return Snapshot{}, fmt.Errorf("encode request %s message %d: %w", request.ID, j, err)
			}
			refs[j], err = s.writeRequestMessage(snap.Run.ID, raw, len(saved) == 0)
			if err != nil {
				return Snapshot{}, fmt.Errorf("store request %s message %d: %w", request.ID, j, err)
			}
			saved[message.ID] = savedMessage{message, refs[j]}
		}
		request.MessageRefs = refs
		request.Messages = nil
	}
	return snap, nil
}

func (s *Store) hydrateRequestMessages(snap *Snapshot) error {
	if snap == nil {
		return nil
	}
	// Like pi's session entry index, resolve a saved identity once per read.
	// Keep only pointers into this snapshot; later loads must recheck CAS bytes.
	decoded := make(map[string]*Message)
	for i := range snap.Requests {
		request := &snap.Requests[i]
		if len(request.MessageRefs) == 0 {
			continue
		}
		messages := make([]Message, len(request.MessageRefs))
		for j, hash := range request.MessageRefs {
			if previous, ok := decoded[hash]; ok {
				messages[j] = *previous
				messages[j].ToolCalls = slices.Clone(previous.ToolCalls)
				messages[j].Attachments = slices.Clone(previous.Attachments)
				continue
			}
			raw, err := s.readRequestMessage(snap.Run.ID, hash)
			if err != nil {
				return fmt.Errorf("load request %s message %d: %w", request.ID, j, err)
			}
			if err = json.Unmarshal(raw, &messages[j]); err != nil {
				return fmt.Errorf("decode request %s message %d: %w", request.ID, j, err)
			}
			message := &messages[j]
			clear(message.ToolCalls[len(message.ToolCalls):cap(message.ToolCalls)])
			clear(message.Attachments[len(message.Attachments):cap(message.Attachments)])
			decoded[hash] = message
		}
		request.Messages = messages
		request.MessageRefs = nil
	}
	return nil
}

func (s *Store) writeRequestMessage(runID string, raw []byte, syncParents bool) (string, error) {
	if !validRequestMessageRunID(runID) {
		return "", fmt.Errorf("invalid request message run id")
	}
	digest := sha256.Sum256(raw)
	hash := hex.EncodeToString(digest[:])
	if err := writeRequestMessageFile(s.root, runID, hash, raw, syncParents); err != nil {
		return "", err
	}
	return hash, nil
}

func (s *Store) readRequestMessage(runID, hash string) ([]byte, error) {
	if len(hash) != sha256.Size*2 {
		return nil, fmt.Errorf("invalid request message reference")
	}
	decoded, err := hex.DecodeString(hash)
	if err != nil || len(decoded) != sha256.Size {
		return nil, fmt.Errorf("invalid request message reference")
	}
	raw, err := readRequestMessageFile(s.root, runID, hash)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(raw)
	if !bytes.Equal(digest[:], decoded) {
		return nil, fmt.Errorf("request message content hash mismatch: %s", hash)
	}
	return raw, nil
}

func requestMessagePurgeEntry(runID string) string {
	return "req-v2-" + base64.RawURLEncoding.EncodeToString([]byte(runID))
}

func requestMessageRunIDFromPurgeEntry(name string) (string, bool) {
	if strings.HasPrefix(name, "req-v2-") {
		encoded := strings.TrimPrefix(name, "req-v2-")
		decoded, err := base64.RawURLEncoding.DecodeString(encoded)
		if err != nil {
			return "", false
		}
		runID := string(decoded)
		return runID, validRequestMessageRunID(runID) && requestMessagePurgeEntry(runID) == name
	}
	if strings.HasPrefix(name, "req-") {
		runID := strings.TrimPrefix(name, "req-")
		return runID, validPurgeHex(runID, 16)
	}
	return "", false
}

func validRequestMessageRunID(runID string) bool {
	return runID != "" && runID != "." && runID != ".." && !strings.ContainsAny(runID, `/\`)
}

func requestMessageRootExists(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("not an owned request history directory: %s", path)
	}
	return true, nil
}

func (s *Store) pruneRequestMessages(snap Snapshot) error {
	if !validRequestMessageRunID(snap.Run.ID) {
		return fmt.Errorf("invalid request message run id")
	}
	used := make(map[string]bool)
	for _, request := range snap.Requests {
		for _, hash := range request.MessageRefs {
			used[hash] = true
		}
	}
	return pruneRequestMessageFiles(s.root, snap.Run.ID, used)
}

func validRequestMessageFileName(name string) bool {
	return validPurgeHex(name, 32) || strings.HasPrefix(name, ".request-message-")
}
