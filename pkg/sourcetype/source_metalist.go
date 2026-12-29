package sourcetype

import "encoding/json/v2"

// Metalist maps string metadata keys to single string values. It marshals to
// and unmarshals from a JSON array of {key, value} objects for Elasticsearch
// compatibility.
type Metalist map[string]string

// UnmarshalJSON decodes a JSON array of {key, value} objects into the map.
func (ml *Metalist) UnmarshalJSON(b []byte) error {
	type kv struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	var arr []kv

	m := Metalist{}
	if err := json.Unmarshal(b, &arr); err != nil {
		return err
	}
	for _, val := range arr {
		m[val.Key] = val.Value
	}
	*ml = m
	return nil
}

// MarshalJSON encodes the map as a JSON array of {key, value} objects.
func (ml Metalist) MarshalJSON() ([]byte, error) {
	type kv struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	var arr []kv
	for key, val := range ml {
		arr = append(arr, kv{Key: key, Value: val})
	}
	return json.Marshal(arr)
}
