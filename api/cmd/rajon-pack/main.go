// Command rajon-pack složí jeden herní balíček .rajon z portrétu a receptu.
//
//	rajon-pack -name Jirka -attrs '{"gender":"man",...}' -png portrait.png -out jirka.rajon
//
// Volá ho bin/rajon-cast pro každou postavu obsazení. Atributy mimo
// data/rajon.yaml do balíčku nepustí (viz internal/rajon).
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"image/png"
	"os"
	"path/filepath"

	"github.com/ol1n/avatar/api/internal/attrs"
	"github.com/ol1n/avatar/api/internal/rajon"
)

func main() {
	data := flag.String("data", "../data", "adresář s daty (rajon.yaml, attributes.yaml)")
	name := flag.String("name", "", "jméno postavy")
	attrsJSON := flag.String("attrs", "{}", "atributy receptu jako JSON")
	pngPath := flag.String("png", "", "portrét (PNG, čtverec)")
	out := flag.String("out", "", "kam zapsat .rajon")
	flag.Parse()

	if err := run(*data, *name, *attrsJSON, *pngPath, *out); err != nil {
		fmt.Fprintln(os.Stderr, "rajon-pack:", err)
		os.Exit(1)
	}
}

func run(data, name, attrsJSON, pngPath, out string) error {
	if name == "" || pngPath == "" || out == "" {
		return fmt.Errorf("chybí -name, -png nebo -out")
	}
	spec, err := rajon.LoadSpec(filepath.Join(data, "rajon.yaml"))
	if err != nil {
		return err
	}
	table, err := attrs.Load(filepath.Join(data, "attributes.yaml"))
	if err != nil {
		return err
	}
	if err := spec.Validate(table); err != nil {
		return err
	}

	var v map[string]any
	if err := json.Unmarshal([]byte(attrsJSON), &v); err != nil {
		return fmt.Errorf("-attrs: %w", err)
	}
	f, err := os.Open(pngPath)
	if err != nil {
		return fmt.Errorf("portrét: %w", err)
	}
	img, err := png.Decode(f)
	f.Close()
	if err != nil {
		return fmt.Errorf("portrét %s: %w", pngPath, err)
	}

	var buf bytes.Buffer
	if err := rajon.Pack(&buf, spec, name, v, img); err != nil {
		return err
	}
	// Kontrola výstupu: balíček se musí dát přečíst zpět.
	if _, _, err := rajon.Read(buf.Bytes()); err != nil {
		return fmt.Errorf("složený balíček nejde přečíst: %w", err)
	}
	if err := os.WriteFile(out, buf.Bytes(), 0o644); err != nil {
		return fmt.Errorf("zápis %s: %w", out, err)
	}
	return nil
}
