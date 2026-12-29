package main

import (
	"encoding/json/v2"
	"fmt"
	"go.ub.unibas.ch/metastring/pkg/metaString"
	"go.ub.unibas.ch/metastring/pkg/multilangString"
)

func main() {
	// 1. Unmarshal metaString.MetaString from a string
	msJson := `"hello world"`
	ms := &metaString.MetaString{}
	if err := json.Unmarshal([]byte(msJson), ms); err != nil {
		fmt.Printf("1. Failed to unmarshal MetaString: %v\n", err)
	} else {
		fmt.Printf("1. MetaString: %s\n", ms.String())
	}

	// 2. Unmarshal multilangString.MultiLangString from an array of strings
	mlsJson := `["hello world", "bonjour le monde"]`
	mls := &multilangString.MultiLangString{}
	if err := json.Unmarshal([]byte(mlsJson), mls); err != nil {
		fmt.Printf("2. Failed to unmarshal MultiLangString: %v\n", err)
	} else {
		fmt.Printf("2. MultiLangString length: %d\n", len(*mls))
		for i, s := range *mls {
			fmt.Printf("  [%d]: %s\n", i, s.String())
		}
	}

	// 3. What happens if we try to unmarshal an array into a single MetaString?
	ms2Json := `["hello world"]`
	ms2 := &metaString.MetaString{}
	if err := json.Unmarshal([]byte(ms2Json), ms2); err != nil {
		fmt.Printf("3. Expected failure unmarshaling array into MetaString: %v\n", err)
	} else {
		fmt.Printf("3. MetaString from array: %s\n", ms2.String())
	}
}
