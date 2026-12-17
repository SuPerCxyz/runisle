package main

import (
	"context"
	"encoding/json"
	"log"
	"os"

	"runisle/internal/connector"
	"runisle/internal/nativeguest"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "checkpoint-git" && os.Geteuid() != 0 {
		pack := os.NewFile(3, "checkpoint-git-pack")
		if pack == nil {
			log.Fatal("missing Git checkpoint pack file")
		}
		if info, err := pack.Stat(); err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
			log.Fatal("invalid Git checkpoint pack file")
		}
		defer pack.Close()
		projection, err := connector.CollectGitCheckpoint(context.Background(), ".", pack)
		if err != nil {
			log.Fatal(err)
		}
		if err := json.NewEncoder(os.Stdout).Encode(projection); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := nativeguest.Run(); err != nil {
		log.Fatal(err)
	}
}
