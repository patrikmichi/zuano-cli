package signing

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// DecodeStrict reads one JSON document into maps, slices and scalars, with
// numbers kept as json.Number. A repeated object key at any depth is refused,
// because a parser that keeps the last one would verify bytes it did not show.
func DecodeStrict(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	v, err := strictValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected content after the JSON document")
	}
	return v, nil
}

func strictValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return tok, nil
	}
	switch delim {
	case '{':
		obj := map[string]any{}
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, _ := keyTok.(string)
			if _, dup := obj[key]; dup {
				return nil, fmt.Errorf("the key %q appears twice", key)
			}
			if obj[key], err = strictValue(dec); err != nil {
				return nil, err
			}
		}
		_, err := dec.Token()
		return obj, err
	case '[':
		list := []any{}
		for dec.More() {
			v, err := strictValue(dec)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		_, err := dec.Token()
		return list, err
	}
	return nil, errors.New("unexpected JSON delimiter")
}

// Unambiguous reads one JSON document the way every parser reads it: it
// refuses a repeated key at any depth (see DecodeStrict) and refuses two keys
// of one object that differ only in letter case, which encoding/json treats as
// the same field. It returns the document re-encoded with numbers keeping their
// digits and nothing escaped for HTML, and the decoded tree. Forward the
// re-encoded bytes, not the input, whenever the document was checked.
func Unambiguous(raw []byte) (tree any, encoded []byte, err error) {
	tree, err = DecodeStrict(raw)
	if err != nil {
		return nil, nil, err
	}
	if err := noCaseCollisions(tree); err != nil {
		return nil, nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(tree); err != nil {
		return nil, nil, err
	}
	return tree, bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func noCaseCollisions(v any) error {
	switch x := v.(type) {
	case map[string]any:
		folded := make(map[string]string, len(x))
		for k, child := range x {
			f := strings.ToLower(k)
			if other, dup := folded[f]; dup {
				return fmt.Errorf("the keys %q and %q differ only in case", other, k)
			}
			folded[f] = k
			if err := noCaseCollisions(child); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range x {
			if err := noCaseCollisions(child); err != nil {
				return err
			}
		}
	}
	return nil
}
