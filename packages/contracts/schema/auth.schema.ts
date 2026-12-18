import { type EnumSchema, type ObjectSchema, T } from "./_dsl.ts";

export const UserState = T.Enum("UserState", ["active", "suspended"]);

export const UserDto = T.Object("UserDto", {
  id: T.String(),
  handle: T.String(),
  email: T.String(),
  email_verified: T.Bool(),
  display_name: T.String(),
  avatar_url: T.String(),
  status_text: T.String(),
  state: T.Ref("UserState"),
  created_at: T.Int64(),
  updated_at: T.Int64(),
});

export const RegisterRequest = T.Object("RegisterRequest", {
  handle: T.String(),
  email: T.String(),
  password: T.String(),
  display_name: T.String(),
  verification_code: T.Optional(T.String()),
});

export const LoginRequest = T.Object("LoginRequest", {
  identifier: T.String(),
  password: T.Optional(T.String()),
  verification_code: T.Optional(T.String()),
  device_id: T.String(),
  device_name: T.String(),
  client_kind: T.Ref("ClientKind"),
});

export const RefreshRequest = T.Object("RefreshRequest", {
  refresh_token: T.String(),
  device_id: T.String(),
});

export const AuthResponse = T.Object("AuthResponse", {
  access_token: T.String(),
  refresh_token: T.String(),
  expires_in: T.Int64(),
  user: T.Ref("UserDto"),
});

export const LogoutRequest = T.Object("LogoutRequest", {
  refresh_token: T.Optional(T.String()),
  session_id: T.Optional(T.String()),
});

export const LogoutResponse = T.Object("LogoutResponse", {
  revoked: T.Bool(),
});

export const SsoProviderDto = T.Object("SsoProviderDto", {
  provider: T.String(),
  display_name: T.String(),
  authorize_url: T.String(),
});

export const SsoProvidersResponse = T.Object("SsoProvidersResponse", {
  providers: T.Array(T.Ref("SsoProviderDto")),
});

export const SsoAuthorizeResponse = T.Object("SsoAuthorizeResponse", {
  authorize_url: T.String(),
  state: T.String(),
});

export const SsoCallbackRequest = T.Object("SsoCallbackRequest", {
  code: T.String(),
  state: T.String(),
  code_verifier: T.String(),
  redirect_uri: T.String(),
  device_id: T.String(),
  device_name: T.String(),
  client_kind: T.Ref("ClientKind"),
});

export const JwkDto = T.Object("JwkDto", {
  kty: T.String(),
  crv: T.String(),
  kid: T.String(),
  use: T.String(),
  alg: T.String(),
  x: T.String(),
  y: T.Optional(T.String()),
});

export const JwksResponse = T.Object("JwksResponse", {
  keys: T.Array(T.Ref("JwkDto")),
});

export const ChannelTicketRequest = T.Object("ChannelTicketRequest", {
  channel_id: T.String(),
});

export const ChannelTicketResponse = T.Object("ChannelTicketResponse", {
  ticket_jwt: T.String(),
  expires_at: T.Int64(),
  channel_id: T.String(),
});

export const UpdateMyProfileRequest = T.Object("UpdateMyProfileRequest", {
  display_name: T.Optional(T.String()),
  avatar_url: T.Optional(T.String()),
  status_text: T.Optional(T.String()),
});

export const UpdateMyProfileResponse = T.Object("UpdateMyProfileResponse", {
  user: T.Ref("UserDto"),
});

export const AUTH_ENUMS: readonly EnumSchema[] = [UserState];

export const AUTH_OBJECTS: readonly ObjectSchema[] = [
  UserDto,
  RegisterRequest,
  LoginRequest,
  RefreshRequest,
  AuthResponse,
  LogoutRequest,
  LogoutResponse,
  SsoProviderDto,
  SsoProvidersResponse,
  SsoAuthorizeResponse,
  SsoCallbackRequest,
  JwkDto,
  JwksResponse,
  ChannelTicketRequest,
  ChannelTicketResponse,
  UpdateMyProfileRequest,
  UpdateMyProfileResponse,
];
