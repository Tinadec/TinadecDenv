using System.Buffers;
using System.Buffers.Binary;
using System.Text.Json;
using System.Text.Json.Serialization.Metadata;
using TinadecDenv.Contracts.Generated;

namespace TinadecDenv.Protocol.Framing;

/// <summary>
/// Zero-reflection JSON payload serializer/deserializer over DenvJsonContext.Default
/// plus Ping/Pong 8-byte Big-Endian timestamp helpers.
/// </summary>
public static class WireJsonCodec
{
    public static byte[] SerializeEnvelope<T>(string op, T data, JsonTypeInfo<T> dataTypeInfo)
    {
        ArgumentException.ThrowIfNullOrEmpty(op);
        ArgumentNullException.ThrowIfNull(dataTypeInfo);

        var writerBuffer = new ArrayBufferWriter<byte>(256);
        using var jsonWriter = new Utf8JsonWriter(writerBuffer);
        jsonWriter.WriteStartObject();
        jsonWriter.WriteString("op", op);
        jsonWriter.WritePropertyName("data");
        JsonSerializer.Serialize(jsonWriter, data, dataTypeInfo);
        jsonWriter.WriteEndObject();
        jsonWriter.Flush();
        return writerBuffer.WrittenSpan.ToArray();
    }

    public static byte[] EncodeJsonEventFrame<T>(
        WireFrameCodec codec,
        byte channelId,
        string op,
        T data,
        JsonTypeInfo<T> dataTypeInfo,
        uint requestOrStreamId = 0,
        ushort flags = WireFlag.None,
        bool allowCompression = true)
    {
        ArgumentNullException.ThrowIfNull(codec);
        var jsonBytes = SerializeEnvelope(op, data, dataTypeInfo);
        return codec.Encode(channelId, WireFrameKind.JsonEvent, flags, requestOrStreamId, jsonBytes, allowCompression);
    }

    public static byte[] EncodeAckFrame<T>(
        WireFrameCodec codec,
        byte channelId,
        uint requestId,
        T data,
        JsonTypeInfo<T> dataTypeInfo,
        bool isError = false,
        bool allowCompression = true)
    {
        ArgumentNullException.ThrowIfNull(codec);
        ArgumentNullException.ThrowIfNull(dataTypeInfo);

        var jsonBytes = JsonSerializer.SerializeToUtf8Bytes(data, dataTypeInfo);
        var flags = isError ? WireFlag.Error : WireFlag.None;
        return codec.Encode(channelId, WireFrameKind.Ack, flags, requestId, jsonBytes, allowCompression);
    }

    public static byte[] EncodeAckEnvelopeFrame<T>(
        WireFrameCodec codec,
        byte channelId,
        uint requestId,
        string op,
        T data,
        JsonTypeInfo<T> dataTypeInfo,
        bool isError = false,
        bool allowCompression = true)
    {
        ArgumentNullException.ThrowIfNull(codec);
        var jsonBytes = SerializeEnvelope(op, data, dataTypeInfo);
        var flags = isError ? WireFlag.Error : WireFlag.None;
        return codec.Encode(channelId, WireFrameKind.Ack, flags, requestId, jsonBytes, allowCompression);
    }

    public static byte[] EncodeErrorAckFrame(
        WireFrameCodec codec,
        byte channelId,
        uint requestId,
        ProblemDetails problem)
    {
        ArgumentNullException.ThrowIfNull(codec);
        ArgumentNullException.ThrowIfNull(problem);
        return EncodeAckFrame(codec, channelId, requestId, problem, DenvJsonContext.Default.ProblemDetails, isError: true);
    }

    public static byte[] EncodePingFrame(WireFrameCodec codec, long? timestampMs = null, uint requestId = 0)
    {
        ArgumentNullException.ThrowIfNull(codec);
        if (timestampMs is null)
        {
            return codec.Encode(WireChannel.Ctrl, WireFrameKind.Ping, WireFlag.None, requestId, ReadOnlySpan<byte>.Empty, allowCompression: false);
        }

        Span<byte> payload = stackalloc byte[8];
        BinaryPrimitives.WriteInt64BigEndian(payload, timestampMs.Value);
        return codec.Encode(WireChannel.Ctrl, WireFrameKind.Ping, WireFlag.None, requestId, payload, allowCompression: false);
    }

    public static byte[] EncodePongFrame(WireFrameCodec codec, long? timestampMs = null, uint requestId = 0)
    {
        ArgumentNullException.ThrowIfNull(codec);
        if (timestampMs is null)
        {
            return codec.Encode(WireChannel.Ctrl, WireFrameKind.Pong, WireFlag.None, requestId, ReadOnlySpan<byte>.Empty, allowCompression: false);
        }

        Span<byte> payload = stackalloc byte[8];
        BinaryPrimitives.WriteInt64BigEndian(payload, timestampMs.Value);
        return codec.Encode(WireChannel.Ctrl, WireFrameKind.Pong, WireFlag.None, requestId, payload, allowCompression: false);
    }

    public static long? ReadPingPongTimestamp(WireFrame frame)
    {
        ArgumentNullException.ThrowIfNull(frame);
        if (frame.FrameType != WireFrameKind.Ping && frame.FrameType != WireFrameKind.Pong)
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.InvalidPingPongPayload,
                $"Expected Ping or Pong frame, got frame type 0x{frame.FrameType:X2}.");
        }

        var span = frame.Payload.Span;
        return span.Length switch
        {
            0 => null,
            8 => BinaryPrimitives.ReadInt64BigEndian(span),
            _ => throw new WireProtocolException(
                WireProtocolErrorKind.InvalidPingPongPayload,
                $"Ping/Pong payload must be 0 or 8 bytes, got {span.Length} bytes."),
        };
    }

    public static WireEnvelope DecodeEnvelope(WireFrame frame)
    {
        ArgumentNullException.ThrowIfNull(frame);
        try
        {
            var envelope = JsonSerializer.Deserialize(frame.Payload.Span, DenvJsonContext.Default.WireEnvelope);
            return envelope ?? throw new WireProtocolException(
                WireProtocolErrorKind.InvalidJsonPayload,
                "WireEnvelope JSON deserialized to null.");
        }
        catch (JsonException ex)
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.InvalidJsonPayload,
                $"Failed to decode WireEnvelope JSON: {ex.Message}",
                ex);
        }
    }

    public static T DecodeEnvelopeData<T>(WireEnvelope envelope, JsonTypeInfo<T> dataTypeInfo)
    {
        ArgumentNullException.ThrowIfNull(envelope);
        ArgumentNullException.ThrowIfNull(dataTypeInfo);
        try
        {
            var result = envelope.Data.Deserialize(dataTypeInfo);
            return result ?? throw new WireProtocolException(
                WireProtocolErrorKind.InvalidJsonPayload,
                $"WireEnvelope data for op '{envelope.Op}' deserialized to null.");
        }
        catch (JsonException ex)
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.InvalidJsonPayload,
                $"Failed to decode WireEnvelope data for op '{envelope.Op}': {ex.Message}",
                ex);
        }
    }

    public static T DecodePayload<T>(WireFrame frame, JsonTypeInfo<T> typeInfo)
    {
        ArgumentNullException.ThrowIfNull(frame);
        ArgumentNullException.ThrowIfNull(typeInfo);

        try
        {
            var span = frame.Payload.Span;
            // Support both direct payload objects and WireEnvelope { "op": ..., "data": ... } payloads.
            using var doc = JsonDocument.Parse(span.ToArray());
            if (doc.RootElement.ValueKind == JsonValueKind.Object &&
                doc.RootElement.TryGetProperty("op", out var opProp) &&
                opProp.ValueKind == JsonValueKind.String &&
                doc.RootElement.TryGetProperty("data", out var dataProp))
            {
                var wrapped = dataProp.Deserialize(typeInfo);
                return wrapped ?? throw new WireProtocolException(
                    WireProtocolErrorKind.InvalidJsonPayload,
                    $"Wrapped ACK payload for op '{opProp.GetString()}' deserialized to null.");
            }

            var direct = JsonSerializer.Deserialize(span, typeInfo);
            return direct ?? throw new WireProtocolException(
                WireProtocolErrorKind.InvalidJsonPayload,
                "JSON payload deserialized to null.");
        }
        catch (WireProtocolException)
        {
            throw;
        }
        catch (JsonException ex)
        {
            throw new WireProtocolException(
                WireProtocolErrorKind.InvalidJsonPayload,
                $"Failed to decode JSON payload: {ex.Message}",
                ex);
        }
    }

    public static ProblemDetails DecodeProblemDetails(WireFrame frame)
    {
        ArgumentNullException.ThrowIfNull(frame);
        return DecodePayload(frame, DenvJsonContext.Default.ProblemDetails);
    }
}
