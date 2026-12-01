package main

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

func hillIndex(input io.Reader, version string) ([]byte, error) {
	if version != "18.6" {
		return nil, fmt.Errorf("expected DoBIH v18.6")
	}
	reader := csv.NewReader(input)
	reader.TrimLeadingSpace = true
	header, err := reader.Read()
	if err != nil {
		return nil, err
	}
	cols := map[string]int{}
	for i, col := range header {
		cols[col] = i
	}
	for _, col := range []string{"Country", "Classification", "Number", "Name", "Metres", "Latitude", "Longitude"} {
		if _, ok := cols[col]; !ok {
			return nil, fmt.Errorf("missing DoBIH column %s", col)
		}
	}
	d := walks.HillDataset{SchemaVersion: 1, Source: walks.HillSource{Name: "DoBIH", Version: version, Attribution: "The Database of British and Irish Hills v" + version, URL: walks.HillSourceURL, License: walks.HillLicense, Modifications: "Filtered to Scottish hill classes and matched to walk summit names."}}
	for {
		row, err := reader.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if row[cols["Country"]] != "S" {
			continue
		}
		h := walks.Hill{Name: strings.TrimSpace(row[cols["Name"]])}
		for _, code := range strings.Split(row[cols["Classification"]], ",") {
			class := map[string]string{"M": "Munro", "MT": "Munro Top", "C": "Corbett", "G": "Graham", "D": "Donald"}[strings.TrimSpace(code)]
			if class != "" {
				h.Classes = append(h.Classes, class)
			}
		}
		if len(h.Classes) == 0 {
			continue
		}
		h.Number, err = strconv.Atoi(row[cols["Number"]])
		if err != nil {
			return nil, err
		}
		for key, dest := range map[string]*float64{"Metres": &h.HeightM, "Latitude": &h.Lat, "Longitude": &h.Lon} {
			*dest, err = strconv.ParseFloat(row[cols[key]], 64)
			if err != nil {
				return nil, err
			}
		}
		d.Hills = append(d.Hills, h)
	}
	sort.Slice(d.Hills, func(i, j int) bool { return d.Hills[i].Number < d.Hills[j].Number })
	body, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	_, err = walks.ParseHills(body, version)
	return body, err
}
