// instagram-app-login - Logs in to Instagram the way its Android app does, one question at a time.
// Copyright (C) 2026 Nalin Gupta
//
// This program is free software: you can redistribute it and/or modify it under the terms of the GNU Affero General
// Public License as published by the Free Software Foundation, either version 3 of the License, or (at your option) any
// later version. It is distributed WITHOUT ANY WARRANTY. See the LICENSE file.

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"
	_ "time/tzdata" // TZ says where the user is, and small servers have no list of time zones.
)

// Start is the first line of input. Without a password the program only opens the login, which shows that Instagram can be reached.
type Start struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Proxy    string `json:"proxy"`
	Phone    Phone  `json:"phone"`
}

// Answer is every later line of input. Which field is used depends on the question.
type Answer struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Code     string `json:"code"`
	Choice   string `json:"choice"`
	Action   string `json:"action"` // another | resend
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Stdin, os.Stdout); err != nil {
		os.Exit(1)
	}
}

func run(ctx context.Context, input io.Reader, output io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lines := bufio.NewReader(input)
	var start Start
	if line, err := lines.ReadBytes('\n'); len(line) == 0 {
		return err
	} else if json.Unmarshal(line, &start) != nil {
		return errors.New("the first line can't be read") // Without its contents, which include the password.
	}

	answers := make(chan Answer)
	if start.Password != "" {
		go func() {
			defer cancel() // Whoever started this is gone.
			for {
				line, err := lines.ReadBytes('\n')
				var answer Answer
				if len(line) > 0 && json.Unmarshal(line, &answer) == nil {
					select {
					case answers <- answer:
					case <-ctx.Done():
						return
					}
				}
				if err != nil {
					return
				}
			}
		}()
	}

	teller := &Teller{out: json.NewEncoder(output), secrets: []string{start.Username, start.Password}}
	flow, err := NewInstagram(start.Proxy, start.Phone, teller)
	if err != nil {
		teller.Tell(Message{Error: &Problem{Code: "internal", Detail: "the proxy's address can't be used"}})
		return err
	}
	login := &Login{flow: flow, teller: teller, answers: answers, username: start.Username}
	return login.Run(ctx, start)
}
