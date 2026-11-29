package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

type request struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	ID     int64           `json:"id"`
}

func respond(id int64, result any) {
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"result":  result,
		"id":      id,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "encode response: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(string(payload))
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: stdiohelper <scenario>")
		os.Exit(2)
	}
	scenario := os.Args[1]
	if scenario == "exit-immediately" {
		os.Exit(3)
	}

	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var req request
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			continue
		}

		switch req.Method {
		case "initialize":
			if scenario == "garbage" {
				fmt.Println("this is not json")
				fmt.Println(`{"jsonrpc":"2.0","result":"orphan","id":999}`)
			}
			respond(req.ID, "initialized")
		case "execute":
			switch scenario {
			case "roundtrip":
				respond(req.ID, "echo:"+string(req.Params))
			case "garbage":
				fmt.Println("garbage before the response")
				fmt.Println(`{"not":"a response"`)
				respond(req.ID, "survived garbage")
			case "exit-mid-call":
				os.Exit(4)
			case "silent":
				// Deliberately no response; the host's call deadline must bound it.
			}
		}
	}
}
