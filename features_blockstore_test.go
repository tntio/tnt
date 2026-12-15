package main_test

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"

	"gitea.com/tnthub/tnt/internal/api"
)

func featureBlockSize(raw string) (int64, error) {
	return api.ParseBlockSize(raw)
}

// featureFileSize accepts plain byte sizes and binary suffixes without the
// block-size extent alignment rule, so a scenario can make a small file.
func featureFileSize(raw string) (int64, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return 0, fmt.Errorf("invalid file size %q", raw)
	}
	multiplier := int64(1)
	digits := text
	switch text[len(text)-1] {
	case 'K', 'k':
		multiplier = 1 << 10
		digits = text[:len(text)-1]
	case 'M', 'm':
		multiplier = 1 << 20
		digits = text[:len(text)-1]
	case 'G', 'g':
		multiplier = 1 << 30
		digits = text[:len(text)-1]
	case 'B', 'b':
		digits = text[:len(text)-1]
	}
	if digits == "" {
		return 0, fmt.Errorf("invalid file size %q", raw)
	}
	var n int64
	for _, r := range digits {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("invalid file size %q", raw)
		}
		n = n*10 + int64(r-'0')
	}
	if n*multiplier <= 0 {
		return 0, fmt.Errorf("invalid file size %q", raw)
	}
	return n * multiplier, nil
}

// featureBlockStoreRepo is the fake object store the block scenarios use.
// It is empty outside TestFeatures.
var featureBlockStoreRepo string

var featureBlockStoreInstance *featureBlockStore

// featureBlockStore is a small in-memory path-style S3 endpoint. It speaks
// just enough of the protocol for blockwriter and the platform's presigned
// URLs: object PUT/GET/HEAD/DELETE, ranged GET and multipart uploads.
type featureBlockStore struct {
	mu      sync.Mutex
	seq     int
	objects map[string][]byte
	uploads map[string]*featureUpload
}

type featureUpload struct {
	key   string
	parts map[int32][]byte
}

func newFeatureBlockStore() *featureBlockStore {
	return &featureBlockStore{
		objects: map[string][]byte{},
		uploads: map[string]*featureUpload{},
	}
}

func (s *featureBlockStore) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq = 0
	s.objects = map[string][]byte{}
	s.uploads = map[string]*featureUpload{}
}

func writeFeatureStoreError(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>%s</Code></Error>`, code)
}

func featureETag(data []byte) string {
	sum := md5.Sum(data)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func (s *featureBlockStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	key := ""
	if i := strings.Index(path, "/"); i >= 0 {
		key = path[i+1:]
	}
	query := r.URL.Query()

	// ListObjectsV2 is how the block sweeper and audit look at the store.
	if r.Method == http.MethodGet && key == "" && query.Get("list-type") == "2" {
		prefix := query.Get("prefix")
		s.mu.Lock()
		keys := make([]string, 0, len(s.objects))
		for k := range s.objects {
			if strings.HasPrefix(k, prefix) {
				keys = append(keys, k)
			}
		}
		s.mu.Unlock()
		sort.Strings(keys)
		type object struct {
			Key string `xml:"Key"`
		}
		result := struct {
			XMLName   xml.Name `xml:"ListBucketResult"`
			Namespace string   `xml:"xmlns,attr"`
			Contents  []object `xml:"Contents"`
			Truncated bool     `xml:"IsTruncated"`
		}{Namespace: "http://s3.amazonaws.com/doc/2006-03-01/"}
		for _, k := range keys {
			result.Contents = append(result.Contents, object{Key: k})
		}
		raw, _ := xml.Marshal(result)
		w.Header().Set("Content-Type", "application/xml")
		w.Write(raw)
		return
	}

	switch r.Method {
	case http.MethodPut:
		body, err := io.ReadAll(r.Body)
		if err != nil {
			writeFeatureStoreError(w, http.StatusBadRequest, "IncompleteBody")
			return
		}
		if uploadID := query.Get("uploadId"); uploadID != "" {
			partNumber, _ := strconv.Atoi(query.Get("partNumber"))
			if partNumber <= 0 {
				writeFeatureStoreError(w, http.StatusBadRequest, "InvalidPart")
				return
			}
			s.mu.Lock()
			upload := s.uploads[uploadID]
			if upload == nil || upload.key != key {
				s.mu.Unlock()
				writeFeatureStoreError(w, http.StatusNotFound, "NoSuchUpload")
				return
			}
			upload.parts[int32(partNumber)] = body
			s.mu.Unlock()
		} else {
			s.mu.Lock()
			s.objects[key] = body
			s.mu.Unlock()
		}
		w.Header().Set("ETag", featureETag(body))
		w.WriteHeader(http.StatusOK)

	case http.MethodPost:
		if _, ok := query["uploads"]; ok {
			s.mu.Lock()
			s.seq++
			id := fmt.Sprintf("upload-%d", s.seq)
			s.uploads[id] = &featureUpload{key: key, parts: map[int32][]byte{}}
			s.mu.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>`, id)
			return
		}
		uploadID := query.Get("uploadId")
		if uploadID != "" {
			s.mu.Lock()
			upload := s.uploads[uploadID]
			if upload == nil || upload.key != key {
				s.mu.Unlock()
				writeFeatureStoreError(w, http.StatusNotFound, "NoSuchUpload")
				return
			}
			numbers := make([]int, 0, len(upload.parts))
			for n := range upload.parts {
				numbers = append(numbers, int(n))
			}
			sort.Ints(numbers)
			var combined []byte
			for _, n := range numbers {
				combined = append(combined, upload.parts[int32(n)]...)
			}
			s.objects[key] = combined
			delete(s.uploads, uploadID)
			s.mu.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?><CompleteMultipartUploadResult></CompleteMultipartUploadResult>`))
			return
		}
		writeFeatureStoreError(w, http.StatusBadRequest, "InvalidRequest")

	case http.MethodDelete:
		if uploadID := query.Get("uploadId"); uploadID != "" {
			s.mu.Lock()
			delete(s.uploads, uploadID)
			s.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		s.mu.Lock()
		delete(s.objects, key)
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)

	case http.MethodHead:
		s.mu.Lock()
		data, ok := s.objects[key]
		s.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
		w.Header().Set("ETag", featureETag(data))
		w.WriteHeader(http.StatusOK)

	case http.MethodGet:
		s.mu.Lock()
		data, ok := s.objects[key]
		s.mu.Unlock()
		if !ok {
			writeFeatureStoreError(w, http.StatusNotFound, "NoSuchKey")
			return
		}
		if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
			parts := strings.SplitN(strings.TrimPrefix(rng, "bytes="), "-", 2)
			start, err1 := strconv.ParseInt(parts[0], 10, 64)
			end, err2 := strconv.ParseInt(parts[1], 10, 64)
			if len(parts) == 2 && err1 == nil && err2 == nil && start >= 0 && end >= start && end < int64(len(data)) {
				slice := data[start : end+1]
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
				w.Header().Set("Content-Length", fmt.Sprintf("%d", len(slice)))
				w.WriteHeader(http.StatusPartialContent)
				w.Write(slice)
				return
			}
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
		w.WriteHeader(http.StatusOK)
		w.Write(data)

	default:
		writeFeatureStoreError(w, http.StatusMethodNotAllowed, "MethodNotAllowed")
	}
}
