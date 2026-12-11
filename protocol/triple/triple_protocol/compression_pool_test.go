/*
 * Licensed to the Apache Software Foundation (ASF) under one or more
 * contributor license agreements.  See the NOTICE file distributed with
 * this work for additional information regarding copyright ownership.
 * The ASF licenses this file to You under the Apache License, Version 2.0
 * (the "License"); you may not use this file except in compliance with
 * the License.  You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package triple_protocol

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

import (
	"dubbo.apache.org/dubbo-go/v3/protocol/triple/triple_protocol/internal/assert"
)

func newGzipTestCompressionPool() *compressionPool {
	return newCompressionPool(
		func() Decompressor { return &gzip.Reader{} },
		func() Compressor { return gzip.NewWriter(io.Discard) },
	)
}

// recordingCompressor records how the pool drives it: the sink passed to Reset
// and the number of Reset and Close calls.
type recordingCompressor struct {
	sink     io.Writer
	resets   int
	closes   int
	closeErr error
}

func (c *recordingCompressor) Write(data []byte) (int, error) {
	return c.sink.Write(data)
}

func (c *recordingCompressor) Close() error {
	c.closes++
	return c.closeErr
}

func (c *recordingCompressor) Reset(writer io.Writer) {
	c.resets++
	c.sink = writer
}

// reverseCompressor is a minimal custom Compressor: it buffers everything
// written to it and flushes the bytes in reverse order on Close.
type reverseCompressor struct {
	sink   io.Writer
	buffer bytes.Buffer
}

func (c *reverseCompressor) Write(data []byte) (int, error) {
	return c.buffer.Write(data)
}

func (c *reverseCompressor) Close() error {
	data := c.buffer.Bytes()
	reversed := make([]byte, len(data))
	for i, b := range data {
		reversed[len(data)-1-i] = b
	}
	c.buffer.Reset()
	_, err := c.sink.Write(reversed)
	return err
}

func (c *reverseCompressor) Reset(writer io.Writer) {
	c.sink = writer
	c.buffer.Reset()
}

// reverseDecompressor reverses the bytes produced by reverseCompressor.
type reverseDecompressor struct {
	source io.Reader
	buffer *bytes.Reader
}

func (d *reverseDecompressor) Read(data []byte) (int, error) {
	if d.buffer == nil {
		compressed, err := io.ReadAll(d.source)
		if err != nil {
			return 0, err
		}
		for i, j := 0, len(compressed)-1; i < j; i, j = i+1, j-1 {
			compressed[i], compressed[j] = compressed[j], compressed[i]
		}
		d.buffer = bytes.NewReader(compressed)
	}
	return d.buffer.Read(data)
}

func (d *reverseDecompressor) Close() error {
	d.buffer = nil
	return nil
}

func (d *reverseDecompressor) Reset(reader io.Reader) error {
	d.source = reader
	d.buffer = nil
	return nil
}

// TestCompressionPoolRoundTrip compresses and decompresses several messages
// with the same pool, verifying that reusing a pooled compressor doesn't leak
// state from one message into the next.
func TestCompressionPoolRoundTrip(t *testing.T) {
	t.Parallel()
	pool := newGzipTestCompressionPool()
	messages := [][]byte{
		nil,
		[]byte("hello"),
		bytes.Repeat([]byte("dubbo-go"), 300),
		[]byte(strings.Repeat("small message ", 16)),
		bytes.Repeat([]byte{0x00, 0xff, 0x7f}, 1024),
	}
	for i, message := range messages {
		compressed := bytes.NewBuffer(nil)
		if err := pool.Compress(compressed, bytes.NewBuffer(message)); err != nil {
			t.Fatalf("compress message %d: %v", i, err)
		}
		decompressed := bytes.NewBuffer(nil)
		if err := pool.Decompress(decompressed, compressed, 0); err != nil {
			t.Fatalf("decompress message %d: %v", i, err)
		}
		assert.Equal(t, decompressed.String(), string(message))
	}
}

// TestCompressionPoolResetsCompressorOncePerMessage verifies that a compressor
// is reset exactly once per message and that a compressor recycled into the
// pool writes to the pool's own writer, whose target has been cleared.
func TestCompressionPoolResetsCompressorOncePerMessage(t *testing.T) {
	t.Parallel()
	var created []*recordingCompressor
	pool := newCompressionPool(
		func() Decompressor { return &gzip.Reader{} },
		func() Compressor {
			compressor := &recordingCompressor{}
			created = append(created, compressor)
			return compressor
		},
	)
	const messages = 8
	for i := 0; i < messages; i++ {
		message := strings.Repeat("message ", i+1)
		compressed := bytes.NewBuffer(nil)
		if err := pool.Compress(compressed, bytes.NewBufferString(message)); err != nil {
			t.Fatalf("compress message %d: %v", i, err)
		}
		// recordingCompressor writes straight through, so the destination must
		// hold exactly this message.
		assert.Equal(t, compressed.String(), message)
	}
	resets := 0
	for i, compressor := range created {
		resets += compressor.resets
		writer, ok := compressor.sink.(*poolWriter)
		if !ok {
			t.Fatalf("compressor %d writes to %T, want *poolWriter", i, compressor.sink)
		}
		if writer.dst != nil {
			t.Fatalf("recycled compressor %d still references %T", i, writer.dst)
		}
	}
	assert.Equal(t, resets, messages)
}

// TestCompressionPoolDiscardsCompressorThatFailsToClose verifies that a
// compressor whose Close fails is dropped instead of being recycled.
func TestCompressionPoolDiscardsCompressorThatFailsToClose(t *testing.T) {
	t.Parallel()
	closeErr := errors.New("close failed")
	var created []*recordingCompressor
	pool := newCompressionPool(
		func() Decompressor { return &gzip.Reader{} },
		func() Compressor {
			compressor := &recordingCompressor{closeErr: closeErr}
			created = append(created, compressor)
			return compressor
		},
	)
	if err := pool.Compress(bytes.NewBuffer(nil), bytes.NewBufferString("first")); err == nil {
		t.Fatal("expected an error when the compressor fails to close")
	}
	if err := pool.Compress(bytes.NewBuffer(nil), bytes.NewBufferString("second")); err == nil {
		t.Fatal("expected an error when the compressor fails to close")
	}
	assert.Equal(t, len(created), 2)
	if created[0] == created[1] {
		t.Fatal("compressor that failed to close was recycled")
	}
	assert.Equal(t, created[0].resets, 1)
	assert.Equal(t, created[1].resets, 1)
}

// TestCompressionPoolCustomCompressor verifies that a Compressor registered
// with WithAcceptCompression and WithCompression keeps working: it is reset
// with the pool's writer and its output reaches the destination buffer.
func TestCompressionPoolCustomCompressor(t *testing.T) {
	t.Parallel()
	const name = "reverse"
	newDecompressor := func() Decompressor { return &reverseDecompressor{} }
	newCompressor := func() Compressor { return &reverseCompressor{} }

	clientConfig, err := newClientConfig("http://localhost/test.CustomCompressor", []ClientOption{
		WithAcceptCompression(name, newDecompressor, newCompressor),
	})
	assert.Nil(t, err)
	handlerConfig := newHandlerConfig("/test.CustomCompressor/Echo", []HandlerOption{
		WithCompression(name, newDecompressor, newCompressor),
	})
	assert.Equal(t, clientConfig.CompressionNames, []string{compressionGzip, name})
	assert.Equal(t, handlerConfig.CompressionNames, []string{compressionGzip, name})

	clientPool := clientConfig.CompressionPools[name]
	handlerPool := handlerConfig.CompressionPools[name]
	assert.NotNil(t, clientPool)
	assert.NotNil(t, handlerPool)

	for i, message := range []string{"first", strings.Repeat("second ", 200)} {
		compressed := bytes.NewBuffer(nil)
		if err := clientPool.Compress(compressed, bytes.NewBufferString(message)); err != nil {
			t.Fatalf("compress message %d: %v", i, err)
		}
		assert.Equal(t, compressed.String(), reverseString(message))
		decompressed := bytes.NewBuffer(nil)
		if err := handlerPool.Decompress(decompressed, compressed, 0); err != nil {
			t.Fatalf("decompress message %d: %v", i, err)
		}
		assert.Equal(t, decompressed.String(), message)
	}
}

// memoryRetainingCompressor models an implementation that only frees its
// temporary working memory in Reset.
type memoryRetainingCompressor struct {
	sink io.Writer
	work []byte
	// releasedOnReset records, for each Reset, whether it had working memory
	// to free.
	releasedOnReset []bool
}

func (c *memoryRetainingCompressor) Write(data []byte) (int, error) {
	if c.work == nil {
		c.work = make([]byte, 1<<20)
	}
	return c.sink.Write(data)
}

func (c *memoryRetainingCompressor) Close() error {
	return nil
}

func (c *memoryRetainingCompressor) Reset(writer io.Writer) {
	c.releasedOnReset = append(c.releasedOnReset, c.work != nil)
	c.work = nil
	c.sink = writer
}

// TestCompressionPoolDefersStateRelease documents the behavior change for
// compressors that release temporary working memory in Reset. The pool no
// longer resets a compressor when it is recycled, so that memory stays with
// the pooled compressor until the next message takes it out of the pool. The
// pooled compressor's writer target is still cleared, so it holds no reference
// to the caller's buffer.
func TestCompressionPoolDefersStateRelease(t *testing.T) {
	t.Parallel()
	var created []*memoryRetainingCompressor
	pool := newCompressionPool(
		func() Decompressor { return &gzip.Reader{} },
		func() Compressor {
			compressor := &memoryRetainingCompressor{}
			created = append(created, compressor)
			return compressor
		},
	)
	const messages = 8
	for i := 0; i < messages; i++ {
		if err := pool.Compress(bytes.NewBuffer(nil), bytes.NewBufferString("message")); err != nil {
			t.Fatalf("compress message %d: %v", i, err)
		}
	}
	resets, deferred := 0, 0
	for i, compressor := range created {
		resets += len(compressor.releasedOnReset)
		for j, released := range compressor.releasedOnReset {
			if j == 0 && released {
				t.Fatalf("compressor %d freed working memory on its first Reset", i)
			}
			if released {
				deferred++
			}
		}
		// Still pooled, so the working memory allocated for the last message
		// is still held.
		if compressor.work == nil {
			t.Fatalf("compressor %d released its working memory while pooled", i)
		}
	}
	assert.Equal(t, resets, messages)
	if deferred == 0 {
		t.Fatal("no compressor had working memory to free on a later Reset")
	}
}

func reverseString(text string) string {
	reversed := make([]byte, len(text))
	for i := 0; i < len(text); i++ {
		reversed[len(text)-1-i] = text[i]
	}
	return string(reversed)
}

// BenchmarkCompressionPoolCompress drives compressionPool.Compress, the full
// path including the pool's own writer, with consecutive messages from a
// single pool. It reports ns/op, B/op and allocs/op: at BestSpeed and for large
// messages the per-message Reset is a small fraction of the total, so any
// regression there would come from the pool's indirection itself.
func BenchmarkCompressionPoolCompress(b *testing.B) {
	for _, level := range []struct {
		name  string
		level int
	}{
		{"Default", gzip.DefaultCompression},
		{"BestSpeed", gzip.BestSpeed},
	} {
		for _, size := range []int{1024, 64 * 1024, 1024 * 1024} {
			b.Run(level.name+"/"+compressionPoolBenchSizeLabel(size), func(b *testing.B) {
				pool := newCompressionPool(
					func() Decompressor { return &gzip.Reader{} },
					func() Compressor { return newCompressionPoolBenchGzipWriter(level.level) },
				)
				message := compressionPoolBenchMessage(size)
				src := bytes.NewBuffer(nil)
				dst := bytes.NewBuffer(nil)
				b.ReportAllocs()
				b.SetBytes(int64(len(message)))
				for b.Loop() {
					src.Reset()
					src.Write(message)
					dst.Reset()
					if err := pool.Compress(dst, src); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func newCompressionPoolBenchGzipWriter(level int) Compressor {
	writer, err := gzip.NewWriterLevel(io.Discard, level)
	if err != nil {
		panic(err)
	}
	return writer
}

func compressionPoolBenchSizeLabel(size int) string {
	if size == 1024*1024 {
		return "1MiB"
	}
	if size == 1024 {
		return "1KiB"
	}
	return fmt.Sprintf("%dKiB", size/1024)
}

// compressionPoolBenchMessage returns a JSON message of exactly size bytes.
func compressionPoolBenchMessage(size int) []byte {
	const prefix = `{"id":12345,"name":"dubbo-go","tags":["triple","gzip"],"payload":"`
	const suffix = `"}`
	message := prefix + strings.Repeat("abcdefghij0123456789", (size-len(prefix)-len(suffix))/20) + suffix
	if len(message) < size {
		message += strings.Repeat(" ", size-len(message))
	}
	return []byte(message[:size])
}
