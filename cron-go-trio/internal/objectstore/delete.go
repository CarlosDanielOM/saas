package objectstore

import (
	"bytes"
	"context"
	"crypto/md5" // S3 DeleteObjects requires Content-MD5.
	"encoding/base64"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"slices"
	"sync"
)

func (c *Client) Delete(ctx context.Context, key string) error {
	resp, err := c.request(ctx, http.MethodDelete, key, nil, nil, 0, shaHex(nil))
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// UniqueKeys returns the distinct nonempty keys in their original order.
func UniqueKeys(keys []string) []string {
	seen := make(map[string]bool, len(keys))
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		if key != "" && !seen[key] {
			seen[key] = true
			out = append(out, key)
		}
	}
	return out
}

// Keep failure order independent of the order concurrent requests settle.
func (c *Client) DeleteKeys(ctx context.Context, keys []string) []string {
	unique := UniqueKeys(keys)
	failed := make([]bool, len(unique))
	jobs := make(chan int)
	var group sync.WaitGroup
	for range min(16, len(unique)) {
		group.Go(func() {
			for i := range jobs {
				failed[i] = c.Delete(ctx, unique[i]) != nil
			}
		})
	}
	for i := range unique {
		jobs <- i
	}
	close(jobs)
	group.Wait()
	out := []string{}
	for i, key := range unique {
		if failed[i] {
			out = append(out, key)
		}
	}
	return out
}

type deleteObject struct {
	Key string `xml:"Key"`
}

type deleteRequest struct {
	XMLName xml.Name       `xml:"http://s3.amazonaws.com/doc/2006-03-01/ Delete"`
	Objects []deleteObject `xml:"Object"`
	Quiet   bool           `xml:"Quiet"`
}

func (c *Client) DeleteObjects(ctx context.Context, keys []string) error {
	for batch := range slices.Chunk(UniqueKeys(keys), 1000) {
		if err := c.deleteBatch(ctx, batch); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) deleteBatch(ctx context.Context, keys []string) error {
	payload := deleteRequest{Quiet: true}
	for _, key := range keys {
		payload.Objects = append(payload.Objects, deleteObject{Key: key})
	}
	data, err := xml.Marshal(payload)
	if err != nil {
		return err
	}
	checksum := md5.Sum(data)
	headers := make(http.Header)
	headers.Set("Content-MD5", base64.StdEncoding.EncodeToString(checksum[:]))
	headers.Set("Content-Type", "application/xml")
	resp, err := c.request(ctx, http.MethodPost, "", headers, bytes.NewReader(data), int64(len(data)), shaHex(data))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var result struct {
		XMLName xml.Name   `xml:"DeleteResult"`
		Errors  []struct{} `xml:"Error"`
	}
	if xml.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&result) != nil {
		return errors.New("invalid S3 delete response")
	}
	if len(result.Errors) > 0 {
		return errors.New("failed to delete clip recommendation previews")
	}
	return nil
}
