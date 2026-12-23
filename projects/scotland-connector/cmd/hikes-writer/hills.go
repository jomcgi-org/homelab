package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/jomcgi/homelab/projects/scotland-connector/internal/walks"
)

// dobihCSV downloads the public DoBIH CSV archive and returns its one CSV.
// The pinned SHA-256 stops a new release at the same URL from changing the
// published index without review.
func dobihCSV(hc *http.Client, address, digest, version string) ([]byte, error) {
	archive, err := download(hc, address, 16<<20)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(archive)
	if got := hex.EncodeToString(sum[:]); got != digest {
		return nil, fmt.Errorf("DoBIH archive sha256 %s, want %s", got, digest)
	}
	files, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, err
	}
	name := "DoBIH_v" + strings.ReplaceAll(version, ".", "_") + ".csv"
	for _, f := range files.File {
		if f.Name != name {
			continue
		}
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer r.Close()
		body, err := io.ReadAll(io.LimitReader(r, 64<<20+1))
		if err == nil && len(body) > 64<<20 {
			err = fmt.Errorf("%s: more than 64 MiB", name)
		}
		return body, err
	}
	return nil, fmt.Errorf("DoBIH archive has no %s", name)
}

// hillIndex converts the DoBIH CSV to the schema-1 Scottish hill index.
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
		// ES is a summit on the border with England, such as Windy Gyle.
		if country := row[cols["Country"]]; country != "S" && country != "ES" {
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
