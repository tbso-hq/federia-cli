package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"
)

var client = &http.Client{
	// Never carry a token to another address.
	CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("unexpected redirect") },
}

var (
	errRefused = errors.New("Federia disconnected this agent, run: federia connect")
	errAway    = errors.New("the server is out of reach")
)

type retryAfter time.Duration

func (retryAfter) Error() string { return "the server answered 429" }

func call(server, token, method, path string, input, output any) error {
	return callContext(context.Background(), server, token, method, path, input, output)
}

// callContext only talks to the server you chose.
func callContext(ctx context.Context, server, token, method, path string, input, output any) error {
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	limit := 30 * time.Second
	if path == "deliveries" {
		limit = 6 * time.Minute // the server answers when a task arrives, or after 5 minutes
	}
	wait, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	request, err := http.NewRequestWithContext(wait, method, server+"/v1/bridge/"+path, body)
	if err != nil {
		return err
	}
	if input != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("User-Agent", "federia-cli/"+version())
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("%w: %w", errAway, err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized {
		return errRefused
	}
	if response.StatusCode >= 500 {
		return fmt.Errorf("%w: it answered %d", errAway, response.StatusCode)
	}
	if path == "mac-requests/poll" && response.StatusCode == http.StatusTooManyRequests {
		header := response.Header.Get("Retry-After")
		if when, err := http.ParseTime(header); err == nil {
			return retryAfter(time.Until(when))
		}
		seconds, _ := strconv.ParseUint(header, 10, 32)
		return retryAfter(time.Duration(seconds) * time.Second)
	}
	if response.StatusCode >= 300 {
		return fmt.Errorf("the server answered %d", response.StatusCode)
	}
	if path == "connection" && method == "DELETE" && response.StatusCode != http.StatusNoContent {
		return errUnexpectedAnswer
	}
	if output == nil {
		return nil
	}
	if path == "mac-requests/poll" || path == "mac-requests" {
		data, err := io.ReadAll(io.LimitReader(response.Body, (1<<16)+1))
		if err != nil {
			return errAway
		}
		if len(data) > 1<<16 || json.Unmarshal(data, output) != nil {
			return errUnexpectedAnswer
		}
		return nil
	}
	return json.NewDecoder(io.LimitReader(response.Body, 1<<16)).Decode(output)
}
