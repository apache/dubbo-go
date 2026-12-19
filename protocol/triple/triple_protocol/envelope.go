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
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
)

import (
	"github.com/dubbogo/gost/log/logger"

	"github.com/quic-go/quic-go/http3"
)

import (
	"dubbo.apache.org/dubbo-go/v3/common/rpcerror"
)

// flagEnvelopeCompressed indicates that the data is compressed. It has the
// same meaning in the gRPC-Web, gRPC-HTTP2, and Triple protocols.
const flagEnvelopeCompressed = 0b00000001

// envelopePrefixSize is the size of the prefix in front of every message: one
// byte of flags and a four-byte message length.
const envelopePrefixSize = 5

// emptyEnvelopePrefix is written to reserve the room for a prefix that is
// filled in later.
var emptyEnvelopePrefix [envelopePrefixSize]byte

var errSpecialEnvelope = errorf(
	CodeUnknown,
	"final message has protocol-specific flags: %w",
	// User code checks for end of stream with errors.Is(err, io.EOF) or triple.IsEnded(err).
	io.EOF,
)

// envelope is a block of arbitrary bytes wrapped in gRPC and Triple's framing
// protocol.
//
// Each message is preceded by a 5-byte prefix. The first byte is a uint8 used
// as a set of bitwise flags, and the remainder is a uint32 indicating the
// message length. gRPC and Triple interpret the bitwise flags differently, so
// envelope leaves their interpretation up to the caller.
type envelope struct {
	Data  *bytes.Buffer
	Flags uint8
}

func (e *envelope) IsSet(flag uint8) bool {
	return e.Flags&flag == flag
}

type envelopeWriter struct {
	writer           io.Writer
	codec            Codec
	backupCodec      Codec
	compressMinBytes int
	compressionPool  *compressionPool
	bufferPool       *bufferPool
	sendMaxBytes     int
	// encodingHeader, when set, receives encodingKey: encodingName just before
	// the first compressed message is written, so a response whose messages
	// all stay uncompressed does not announce a compression. See
	// announceEncoding.
	encodingHeader http.Header
	encodingKey    string
	encodingName   string
}

// announceEncoding sets the pending encoding header, once. Write calls it
// before the first compressed message; a protocol calls it before anything
// that may send the headers earlier, such as a flush.
func (w *envelopeWriter) announceEncoding() {
	if w.encodingHeader != nil {
		w.encodingHeader[w.encodingKey] = []string{w.encodingName}
		w.encodingHeader = nil
	}
}

// marshal and write to socket
func (w *envelopeWriter) Marshal(message any) *Error {
	if message == nil {
		if _, err := w.writer.Write(nil); err != nil {
			if tripleErr, ok := asError(err); ok {
				return tripleErr
			}
			return NewError(CodeUnknown, err)
		}
		return nil
	}
	// Fast path: if the codec can append to a caller-provided buffer, marshal
	// directly into a pooled buffer to avoid the per-request allocation. The
	// buffer starts with room for the envelope prefix, so an uncompressed
	// message goes out in a single write.
	if appender, ok := w.codec.(marshalAppender); ok {
		buffer, err := marshalToPool(w.bufferPool, appender, message, envelopePrefixSize)
		if err != nil {
			// Preserve the backup-codec fallback semantics of the slow path.
			// Only a marshal failure may fall back; write failures (I/O,
			// compression, or the sendMaxBytes limit) are terminal and must
			// never retry through the backup codec.
			if w.backupCodec != nil && w.codec.Name() != w.backupCodec.Name() {
				logger.Debugf("[Triple][Codec] failed to marshal message with primary codec %s, trying fallback codec %s", w.codec.Name(), w.backupCodec.Name())
				return w.marshalWithFallback(w.backupCodec, message)
			}
			return err
		}
		defer w.bufferPool.Put(buffer)
		if size := buffer.Len() - envelopePrefixSize; !w.shouldCompress(size) {
			if err := w.checkSendMaxBytes(size, false); err != nil {
				return err
			}
			return w.writeFrame(buffer.Bytes(), 0)
		}
		// Skip the reserved prefix so the buffer holds just the message.
		buffer.Next(envelopePrefixSize)
		return w.Write(&envelope{Data: buffer})
	}
	return w.marshalWithFallback(w.codec, message)
}

// marshalWithFallback is the slow path: Marshal, falling back to the backup
// codec on error, then wrap the result in a fresh buffer.
func (w *envelopeWriter) marshalWithFallback(codec Codec, message any) *Error {
	raw, err := codec.Marshal(message)
	if err != nil && w.backupCodec != nil && codec.Name() != w.backupCodec.Name() {
		logger.Debugf("[Triple][Codec] failed to marshal message with primary codec %s, trying fallback codec %s", codec.Name(), w.backupCodec.Name())
		raw, err = w.backupCodec.Marshal(message)
	}
	if err != nil {
		return errorf(CodeInternal, "marshal message: %w", rpcerror.Mark(err, rpcerror.Codec))
	}
	// We can't avoid allocating the byte slice, so we may as well reuse it once
	// we're done with it.
	buffer := bytes.NewBuffer(raw)
	defer w.bufferPool.Put(buffer)
	envelope := &envelope{Data: buffer}
	return w.Write(envelope)
}

// shouldCompress reports whether a message of size bytes is compressed.
func (w *envelopeWriter) shouldCompress(size int) bool {
	return w.compressionPool != nil && size >= w.compressMinBytes
}

// Write writes the enveloped message, compressing as necessary. It doesn't
// retain any references to the supplied envelope or its underlying data.
// so we can reuse it.
func (w *envelopeWriter) Write(env *envelope) *Error {
	// compressed || there is no compressionPool || there is no need to compress
	if env.IsSet(flagEnvelopeCompressed) || !w.shouldCompress(env.Data.Len()) {
		if err := w.checkSendMaxBytes(env.Data.Len(), false); err != nil {
			return err
		}
		// write to socket
		return w.write(env)
	}
	data := w.bufferPool.Get()
	defer w.bufferPool.Put(data)
	// Compress after the room reserved for the prefix, so the compressed
	// message also goes out in a single write.
	data.Write(emptyEnvelopePrefix[:])
	if err := w.compressionPool.Compress(data, env.Data); err != nil {
		return err
	}
	if err := w.checkSendMaxBytes(data.Len()-envelopePrefixSize, true); err != nil {
		return err
	}
	// Announce the compression before the write sends the headers.
	w.announceEncoding()
	return w.writeFrame(data.Bytes(), env.Flags|flagEnvelopeCompressed)
}

// checkSendMaxBytes returns an error when a message of size bytes, after any
// compression, exceeds sendMaxBytes.
func (w *envelopeWriter) checkSendMaxBytes(size int, compressed bool) *Error {
	if w.sendMaxBytes <= 0 || size <= w.sendMaxBytes {
		return nil
	}
	if compressed {
		return errorf(CodeResourceExhausted, "compressed message size %d exceeds sendMaxBytes %d", size, w.sendMaxBytes)
	}
	return errorf(CodeResourceExhausted, "message size %d exceeds sendMaxBytes %d", size, w.sendMaxBytes)
}

// maxCoalescedMessage is the largest uncompressed message that write copies
// behind its prefix to send both in one write. Only messages marshaled without
// room for the prefix, by a codec without MarshalAppend, take this copy;
// messages marshaled after reserved room, and compressed ones, go out in one
// write at any size. A larger message leaves in several HTTP/2 DATA frames
// anyway, so it is written after its prefix without the copy.
const maxCoalescedMessage = 64 << 10

// write writes the envelope's prefix and uncompressed message, in one write
// when the message is small enough to copy.
func (w *envelopeWriter) write(env *envelope) *Error {
	if env.Data.Len() > maxCoalescedMessage {
		return w.writeInPieces(env)
	}
	frame := new(bytes.Buffer)
	if w.bufferPool != nil {
		frame = w.bufferPool.Get()
		defer w.bufferPool.Put(frame)
	}
	frame.Grow(envelopePrefixSize + env.Data.Len())
	frame.Write(emptyEnvelopePrefix[:])
	frame.Write(env.Data.Bytes())
	return w.writeFrame(frame.Bytes(), env.Flags)
}

// writeInPieces writes the envelope's prefix, then its message.
func (w *envelopeWriter) writeInPieces(env *envelope) *Error {
	var prefix [envelopePrefixSize]byte
	prefix[0] = env.Flags
	binary.BigEndian.PutUint32(prefix[1:], uint32(env.Data.Len()))
	if _, err := w.writer.Write(prefix[:]); err != nil {
		if tripleErr, ok := asError(err); ok {
			return tripleErr
		}
		return errorf(CodeUnknown, "write envelope: %w", err)
	}
	if _, err := io.Copy(w.writer, env.Data); err != nil {
		if tripleErr, ok := asError(err); ok {
			// For example the end of the call's context.
			return tripleErr
		}
		return errorf(CodeUnknown, "write message: %w", err)
	}
	return nil
}

// writeFrame fills in the envelope prefix at the start of frame, which the
// caller reserved, and writes the prefix and message in a single Write. Over
// HTTP/2, a message written in pieces can leave in several DATA frames.
func (w *envelopeWriter) writeFrame(frame []byte, flags uint8) *Error {
	frame[0] = flags
	binary.BigEndian.PutUint32(frame[1:envelopePrefixSize], uint32(len(frame)-envelopePrefixSize))
	n, err := w.writer.Write(frame)
	if err == nil && n < len(frame) {
		// io.Writer forbids this, but io.Copy reported it for the message.
		err = io.ErrShortWrite
	}
	if err != nil {
		if tripleErr, ok := asError(err); ok {
			// For example the end of the call's context.
			return tripleErr
		}
		if n < envelopePrefixSize {
			// The wording of a failed prefix write, written on its own before.
			return errorf(CodeUnknown, "write envelope: %w", err)
		}
		return errorf(CodeUnknown, "write message: %w", err)
	}
	return nil
}

type envelopeReader struct {
	// ctx is the request context on the handler side, used to report reads cut
	// off by the end of the call; see peerEndedError. Unset on the client.
	ctx             context.Context
	validateEmpty   bool
	reader          io.Reader
	codec           Codec
	backupCodec     Codec // backupCodec is the fallback codec when primary codec fails
	last            envelope
	compressionPool *compressionPool
	bufferPool      *bufferPool
	readMaxBytes    int
}

// Unmarshal reads entire envelope and uses codec to unmarshal
func (r *envelopeReader) Unmarshal(message any) *Error {
	buffer := r.bufferPool.Get()
	defer r.bufferPool.Put(buffer)

	env := &envelope{Data: buffer}
	err := r.Read(env)
	switch {
	case err == nil &&
		(env.Flags == 0 || env.Flags == flagEnvelopeCompressed) &&
		env.Data.Len() == 0:
		// Configured clients must let their selected codec validate empty
		// messages too. Legacy readers retain their historical shortcut.
		var decodeErr error
		if r.validateEmpty {
			decodeErr = r.codec.Unmarshal(nil, message)
		} else if codec, ok := r.codec.(interface{ unmarshalEmpty(any) error }); ok {
			decodeErr = codec.unmarshalEmpty(message)
		}
		if decodeErr != nil {
			return errorf(CodeInvalidArgument, "unmarshal into %T: %w", message, rpcerror.Mark(decodeErr, rpcerror.Codec))
		}
		return nil
	case err != nil && errors.Is(err, io.EOF):
		// The stream has ended. Propagate the EOF to the caller.
		return err
	case err != nil:
		// Something's wrong.
		return err
	}

	data := env.Data
	if data.Len() > 0 && env.IsSet(flagEnvelopeCompressed) {
		if r.compressionPool == nil {
			return errorf(
				CodeInvalidArgument,
				"%w", rpcerror.Mark(errors.New("gRPC protocol error: sent compressed message without Grpc-Encoding header"), rpcerror.Codec),
			)
		}
		decompressed := r.bufferPool.Get()
		defer r.bufferPool.Put(decompressed)
		if err := r.compressionPool.Decompress(decompressed, data, int64(r.readMaxBytes)); err != nil {
			return err
		}
		data = decompressed
	}

	if env.Flags != 0 && env.Flags != flagEnvelopeCompressed {
		// One of the protocol-specific flags are set, so this is the end of the
		// stream. Save the message for protocol-specific code to process and
		// return a sentinel error. Since we've deferred functions to return env's
		// underlying buffer to a pool, we need to keep a copy.
		r.last = envelope{
			Data:  r.bufferPool.Get(),
			Flags: env.Flags,
		}
		// Don't return last to the pool! We're going to reference the data
		// elsewhere.
		if _, err := r.last.Data.ReadFrom(data); err != nil {
			return errorf(CodeUnknown, "copy final envelope: %w", err)
		}
		return errSpecialEnvelope
	}

	if err := r.codec.Unmarshal(data.Bytes(), message); err != nil {
		if r.backupCodec != nil && r.backupCodec.Name() != r.codec.Name() {
			logger.Debugf("[Triple][Codec] failed to unmarshal message with primary codec %s, trying fallback codec %s", r.codec.Name(), r.backupCodec.Name())
			err = r.backupCodec.Unmarshal(data.Bytes(), message)
		}
		if err != nil {
			return errorf(CodeInvalidArgument, "unmarshal into %T: %w", message, rpcerror.Mark(err, rpcerror.Codec))
		}
	}
	return nil
}

// peerEndedError reports a handler's read error with the code of the call's
// end when the read failed because the call ended: the consumer reset the
// stream or dropped the connection, which also ends the request context, or
// the request deadline expired. It returns nil otherwise, and always on the
// client side, where ctx is unset.
func peerEndedError(ctx context.Context, err error) *Error {
	if ctx == nil {
		return nil
	}
	switch ctxErr := ctx.Err(); {
	case errors.Is(ctxErr, context.Canceled):
		return NewError(CodeCanceled, err)
	case errors.Is(ctxErr, context.DeadlineExceeded):
		return NewError(CodeDeadlineExceeded, err)
	}
	// An HTTP/3 consumer can cancel just the request direction, which does not
	// end the request context.
	var h3Err *http3.Error
	if errors.As(err, &h3Err) && h3Err.Remote && h3Err.ErrorCode == http3.ErrCodeRequestCanceled {
		return NewError(CodeCanceled, err)
	}
	return nil
}

func (r *envelopeReader) Read(env *envelope) *Error {
	// Read prefix firstly, then read the packet with length specified by length field
	prefixes := [5]byte{}
	// NOTE: We need to go to ReadFull prefixes and then handle the following steps,
	// because when receiving data using the HTTP/3 protocol, due to the underlying
	// UDP protocol, it often leads to processing the next steps without Read Full,
	// which will cause EOF error.
	prefixBytesRead, err := io.ReadFull(r.reader, prefixes[:])

	switch {
	case (err == nil || errors.Is(err, io.EOF)) &&
		prefixBytesRead == 5 &&
		isSizeZeroPrefix(prefixes):
		// Successfully read prefix and expect no additional data.
		env.Flags = prefixes[0]
		return nil
	case err != nil && errors.Is(err, io.EOF) && prefixBytesRead == 0:
		// The stream ended cleanly. That's expected, but we need to propagate them
		// to the user so that they know that the stream has ended. We shouldn't
		// add any alarming text about protocol errors, though.
		return NewError(CodeUnknown, err)
	case err != nil:
		// Something else has gone wrong - the stream didn't end cleanly.
		if tripleErr, ok := asError(err); ok {
			return tripleErr
		}
		if maxBytesErr := asMaxBytesError(err, "read 5 byte message prefix"); maxBytesErr != nil {
			// We're reading from an http.MaxBytesHandler, and we've exceeded the read limit.
			return maxBytesErr
		}
		if tripleErr := peerEndedError(r.ctx, err); tripleErr != nil {
			return tripleErr
		}
		return errorf(
			CodeInvalidArgument,
			"protocol error: incomplete envelope: %w", err,
		)
	}
	size := int(binary.BigEndian.Uint32(prefixes[1:5]))
	if size < 0 {
		return errorf(CodeInvalidArgument, "message size %d overflowed uint32", size)
	}
	if r.readMaxBytes > 0 && size > r.readMaxBytes {
		_, err := io.CopyN(io.Discard, r.reader, int64(size))
		if err != nil && !errors.Is(err, io.EOF) {
			if tripleErr := peerEndedError(r.ctx, err); tripleErr != nil {
				return tripleErr
			}
			return errorf(CodeUnknown, "read enveloped message: %w", err)
		}
		return errorf(CodeResourceExhausted, "message size %d is larger than configured max %d", size, r.readMaxBytes)
	}
	if size > 0 {
		env.Data.Grow(size)
		// At layer 7, we don't know exactly what's happening down in L4. Large
		// length-prefixed messages may arrive in chunks, so we may need to read
		// the request body past EOF. We also need to take care that we don't retry
		// forever if the message is malformed.
		remaining := int64(size)
		for remaining > 0 {
			bytesRead, err := io.CopyN(env.Data, r.reader, remaining)
			if err != nil && !errors.Is(err, io.EOF) {
				if tripleErr, ok := asError(err); ok {
					// For example the end of the call's context.
					return tripleErr
				}
				if maxBytesErr := asMaxBytesError(err, "read %d byte message", size); maxBytesErr != nil {
					// We're reading from an http.MaxBytesHandler, and we've exceeded the read limit.
					return maxBytesErr
				}
				if tripleErr := peerEndedError(r.ctx, err); tripleErr != nil {
					return tripleErr
				}
				return errorf(CodeUnknown, "read enveloped message: %w", err)
			}
			if errors.Is(err, io.EOF) && bytesRead == 0 {
				// We've gotten zero-length chunk of data. Message is likely malformed,
				// don't wait for additional chunks.
				return errorf(
					CodeInvalidArgument,
					"protocol error: promised %d bytes in enveloped message, got %d bytes",
					size,
					int64(size)-remaining,
				)
			}
			remaining -= bytesRead
		}
	}
	env.Flags = prefixes[0]
	return nil
}

func isSizeZeroPrefix(prefix [5]byte) bool {
	for i := 1; i < 5; i++ {
		if prefix[i] != 0 {
			return false
		}
	}
	return true
}
