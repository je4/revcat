package resolver

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"

	"emperror.dev/errors"
	"github.com/andybalholm/brotli"
	"github.com/dgraph-io/badger/v4"
	"github.com/je4/revcat/v2/pkg/sourcetype"
	"github.com/je4/revcat/v2/tools/graph/model"
	"github.com/je4/utils/v2/pkg/zLogger"
)

// NewBadgerResolver returns a Resolver backed by a local BadgerDB database
// storing Brotli-compressed JSON SourceData entries keyed by signature.
func NewBadgerResolver(logger zLogger.ZLogger, db *badger.DB) Resolver {
	return &badgerResolver{
		logger: logger,
		db:     db,
	}
}

type badgerResolver struct {
	logger zLogger.ZLogger
	db     *badger.DB
}

// LoadEntries reads and Brotli-decompresses SourceData entries for each
// existing signature, silently skipping missing keys.
func (b *badgerResolver) LoadEntries(ctx context.Context, signatures []string) ([]sourcetype.SourceData, error) {
	var result = []sourcetype.SourceData{}
	if err := b.db.View(func(txn *badger.Txn) error {
		for _, signature := range signatures {
			item, err := txn.Get([]byte(signature))
			if err != nil {
				if errors.Is(err, badger.ErrKeyNotFound) {
					continue
				}
				return errors.Wrapf(err, "cannot get item %v", signature)
			}
			if err := item.Value(func(val []byte) error {
				br := brotli.NewReader(bytes.NewReader(val))
				data, err := io.ReadAll(br)
				if err != nil {
					return errors.Wrapf(err, "cannot read from brotli reader")
				}
				source := sourcetype.SourceData{ID: signature}
				if err := json.Unmarshal(data, &source); err != nil {
					return errors.Wrapf(err, "cannot unmarshal source %v", source)
				}

				result = append(result, source)
				return nil
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return result, nil
}

// Search is not implemented for badgerResolver and always returns an error.
func (b *badgerResolver) Search(ctx context.Context, searchType string, query string, facets []*model.InFacet, filter []*model.InFilter, vector []float64, first *int, size *int, cursor *string, sort []*model.SortField) (*model.SearchResult, error) {
	return nil, errors.Errorf("badgerResolver::Search not implemented")
}

func (b *badgerResolver) sourceToMediathekFullEntry(src *sourcetype.SourceData) *model.MediathekFullEntry {
	entry := &model.MediathekFullEntry{
		ID:             src.ID,
		Base:           sourceToMediathekBaseEntry(src),
		Notes:          []*model.Note{},
		Abstract:       []*model.MultiLangString{}, //&src.Abstract,
		ReferencesFull: []*model.MediathekBaseEntry{},
		Extra:          []*model.KeyValue{},
		Media:          []*model.MediaList{},
	}
	var refSignatures = make([]string, 0)
	for _, ref := range src.References {
		if ref.Type == "signature" {
			refSignatures = append(refSignatures, ref.Signature)
		}
	}
	if len(refSignatures) > 0 {
		refs, err := b.LoadEntries(context.Background(), refSignatures)
		if err != nil {
			b.logger.Error().Err(err).Msgf("cannot load references %v", refSignatures)
		}
		for _, ref := range refs {
			if ref.Signature == src.Signature {
				// prevent recursion
				continue
			}
			entry.ReferencesFull = append(entry.ReferencesFull, sourceToMediathekBaseEntry(&ref))
		}
	}
	for _, lang := range src.Abstract.GetNativeLanguages() {
		entry.Abstract = append(entry.Abstract, &model.MultiLangString{
			Lang:       lang.String(),
			Value:      src.Abstract.Get(lang).ContentString(),
			Translated: false,
		})
	}
	for _, lang := range src.Abstract.GetTranslatedLanguages() {
		entry.Abstract = append(entry.Abstract, &model.MultiLangString{
			Lang:       lang.String(),
			Value:      src.Abstract.Get(lang).ContentString(),
			Translated: true,
		})
	}
	for _, note := range src.Notes {
		entry.Notes = append(entry.Notes, &model.Note{
			Title: &note.Title,
			Text:  string(note.Note),
		})
	}
	if src.Extra != nil {
		for key, val := range *src.Extra {
			entry.Extra = append(entry.Extra, &model.KeyValue{
				Key:   key,
				Value: val,
			})
		}
	}
	if src.Media != nil {
		for key, ml := range src.Media {
			mediaList := &model.MediaList{
				Type:  key,
				Items: make([]*model.Media, 0),
			}
			for _, media := range ml {
				mediaList.Items = append(mediaList.Items, sourceMediaToMedia(&media))
			}
			entry.Media = append(entry.Media, mediaList)
		}
	}
	return entry
}

func (b *badgerResolver) MediathekEntries(ctx context.Context, signatures []string) ([]*model.MediathekFullEntry, error) {
	var result = []*model.MediathekFullEntry{}
	docs, err := b.LoadEntries(ctx, signatures)
	if err != nil {
		return nil, errors.Wrapf(err, "cannot load entries %v", signatures)
	}
	for _, doc := range docs {
		result = append(result, b.sourceToMediathekFullEntry(&doc))
	}
	return result, nil
}

func (b *badgerResolver) VectorSearch(ctx context.Context, vector []float64, facets []*model.InFacet, first *int, size *int, cursor *string) (*model.SearchResult, error) {
	return nil, errors.Errorf("badgerResolver::VectorSearch not implemented")
}

func (b *badgerResolver) ReferencesFull(ctx context.Context, obj *model.MediathekFullEntry) ([]*model.MediathekBaseEntry, error) {
	var result = []*model.MediathekBaseEntry{}
	var signatures = []string{}
	for _, ref := range obj.Base.References {
		signatures = append(signatures, ref.Signature)
	}
	docs, err := b.LoadEntries(ctx, signatures)
	if err != nil {
		return nil, errors.Wrapf(err, "cannot load entries %v", signatures)
	}
	for _, doc := range docs {
		result = append(result, sourceToMediathekBaseEntry(&doc))
	}
	return result, nil
}

// StoreEntry marshals data to JSON, compresses it with Brotli, and stores it
// under signature (falling back to data.Signature if signature is empty).
func (b *badgerResolver) StoreEntry(ctx context.Context, signature string, data *sourcetype.SourceData) error {
	if signature == "" && data != nil {
		signature = data.Signature
	}
	if signature == "" {
		return errors.New("signature is empty")
	}
	rawJSON, err := json.Marshal(data)
	if err != nil {
		return errors.Wrapf(err, "cannot marshal source %v", data)
	}
	buf := bytes.NewBuffer([]byte{})
	bw := brotli.NewWriter(buf)
	if _, err := bw.Write(rawJSON); err != nil {
		return errors.Wrapf(err, "cannot brotli compress source %v", signature)
	}
	if err := bw.Close(); err != nil {
		return errors.Wrapf(err, "cannot close brotli writer")
	}
	if err := b.db.Update(func(txn *badger.Txn) error {
		return txn.Set([]byte(signature), buf.Bytes())
	}); err != nil {
		return errors.Wrapf(err, "cannot store item %v in badger", signature)
	}
	return nil
}

// DeleteEntry removes the entry stored under signature. Missing keys are
// ignored without returning an error.
func (b *badgerResolver) DeleteEntry(ctx context.Context, signature string) error {
	if signature == "" {
		return errors.New("signature is empty")
	}
	if err := b.db.Update(func(txn *badger.Txn) error {
		err := txn.Delete([]byte(signature))
		if errors.Is(err, badger.ErrKeyNotFound) {
			return nil
		}
		return err
	}); err != nil {
		return errors.Wrapf(err, "cannot delete item %v from badger", signature)
	}
	return nil
}

var _ Resolver = (*badgerResolver)(nil)
