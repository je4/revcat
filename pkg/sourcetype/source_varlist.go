package sourcetype

import "encoding/json/v2"

// Varlist maps string variable keys to slices of string values. It marshals to
// and unmarshals from a JSON array of {key, value} objects for Elasticsearch
// compatibility.
type Varlist map[string][]string

// UnmarshalJSON decodes a JSON array of {key, value} objects into the map.
func (vl *Varlist) UnmarshalJSON(b []byte) error {
	type kv struct {
		Key   string   `json:"key"`
		Value []string `json:"value"`
	}
	var arr []kv

	m := Varlist{}
	if err := json.Unmarshal(b, &arr); err != nil {
		return err
	}
	for _, val := range arr {
		m[val.Key] = val.Value
	}
	*vl = m
	return nil
}

// MarshalJSON encodes the map as a JSON array of {key, value} objects.
func (vl Varlist) MarshalJSON() ([]byte, error) {
	type kv struct {
		Key   string   `json:"key"`
		Value []string `json:"value"`
	}
	var arr []kv
	for key, val := range vl {
		arr = append(arr, kv{Key: key, Value: val})
	}
	return json.Marshal(arr)
}

// Append appends values to the slice stored under key, initializing it if needed.
func (vl Varlist) Append(key string, values []string) {
	if _, ok := vl[key]; !ok {
		vl[key] = []string{}
	}
	vl[key] = append(vl[key], values...)
}

// AppendMap appends all key/value slices from mv into vl.
func (vl Varlist) AppendMap(mv map[string][]string) {
	for key, values := range mv {
		vl.Append(key, values)
	}
}

// Unique returns a new Varlist with duplicate values removed per key while
// preserving first-seen order.
func (vl Varlist) Unique() *Varlist {
	// todo: optimize it
	unique := func(arr []string) []string {
		occured := map[string]bool{}
		result := []string{}
		for e := range arr {
			// check if already the mapped
			// variable is set to true or not
			if occured[arr[e]] != true {
				occured[arr[e]] = true
				// Append to result slice.
				result = append(result, arr[e])
			}
		}

		return result
	}
	result := Varlist{}
	for key, values := range vl {
		result.Append(key, unique(values))
	}
	return &result
}
