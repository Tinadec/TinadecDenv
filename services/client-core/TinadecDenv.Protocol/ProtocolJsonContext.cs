using System.Text.Json.Serialization;
using TinadecDenv.Protocol.P2P;
using TinadecDenv.Protocol.Sync;

namespace TinadecDenv.Protocol;

[JsonSourceGenerationOptions(
    PropertyNamingPolicy = JsonKnownNamingPolicy.SnakeCaseLower,
    DefaultIgnoreCondition = JsonIgnoreCondition.WhenWritingNull)]
[JsonSerializable(typeof(OutboxEntry))]
[JsonSerializable(typeof(IReadOnlyList<OutboxEntry>))]
[JsonSerializable(typeof(P2pPartManifest))]
[JsonSerializable(typeof(P2pDirectEndpointCandidate))]
[JsonSerializable(typeof(IReadOnlyList<P2pDirectEndpointCandidate>))]
[JsonSerializable(typeof(P2pTicketClaims))]
[JsonSerializable(typeof(P2pDirectEndpointDescriptor))]
[JsonSerializable(typeof(Dictionary<string, string>))]
internal partial class ProtocolJsonContext : JsonSerializerContext
{
}
