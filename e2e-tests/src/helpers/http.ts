export interface ProblemDetails {
  code: string;
  message: string;
  details?: Record<string, unknown>;
  request_id: string;
  [k: string]: unknown;
}

export interface HttpResponse<T = unknown> {
  status: number;
  headers: Headers;
  body: T;
  rawText: string;
}

export class HttpTestClient {
  readonly baseUrl: string;
  private readonly defaultHeaders: Record<string, string>;

  constructor(baseUrl: string, defaultHeaders: Record<string, string> = {}) {
    this.baseUrl = baseUrl.replace(/\/+$/, '');
    this.defaultHeaders = { ...defaultHeaders };
  }

  withBearer(token: string): HttpTestClient {
    return new HttpTestClient(this.baseUrl, {
      ...this.defaultHeaders,
      Authorization: `Bearer ${token}`,
    });
  }

  withHeaders(headers: Record<string, string>): HttpTestClient {
    return new HttpTestClient(this.baseUrl, {
      ...this.defaultHeaders,
      ...headers,
    });
  }

  async request<T = unknown>(
    method: string,
    path: string,
    opts: {
      body?: unknown;
      headers?: Record<string, string>;
      query?: Record<string, string | number | boolean | undefined>;
      rawBody?: BodyInit;
    } = {},
  ): Promise<HttpResponse<T>> {
    const normalizedPath = path.startsWith('/') ? path : `/${path}`;
    const url = new URL(`${this.baseUrl}${normalizedPath}`);
    if (opts.query) {
      for (const [k, v] of Object.entries(opts.query)) {
        if (v !== undefined) {
          url.searchParams.set(k, String(v));
        }
      }
    }

    const headers: Record<string, string> = {
      ...this.defaultHeaders,
      ...opts.headers,
    };

    let body: BodyInit | undefined = opts.rawBody;
    if (opts.body !== undefined && body === undefined) {
      if (!headers['Content-Type'] && !headers['content-type']) {
        headers['Content-Type'] = 'application/json; charset=utf-8';
      }
      body = typeof opts.body === 'string' ? opts.body : JSON.stringify(opts.body);
    }

    const res = await fetch(url.toString(), {
      method: method.toUpperCase(),
      headers,
      body,
      redirect: 'manual',
    });

    const rawText = await res.text();
    let parsed: unknown = rawText;
    const ct = (res.headers.get('content-type') || '').toLowerCase();
    if (
      rawText.length > 0 &&
      (ct.includes('application/json') ||
        ct.includes('application/problem+json') ||
        rawText.trimStart().startsWith('{') ||
        rawText.trimStart().startsWith('['))
    ) {
      try {
        parsed = JSON.parse(rawText);
      } catch {
        parsed = rawText;
      }
    } else if (rawText.length === 0) {
      parsed = null;
    }

    return {
      status: res.status,
      headers: res.headers,
      body: parsed as T,
      rawText,
    };
  }
}

export function assertProblemDetails(
  status: number,
  body: unknown,
  expectedStatus: number | number[],
  expectedCode?: string,
): asserts body is ProblemDetails {
  const allowed = Array.isArray(expectedStatus) ? expectedStatus : [expectedStatus];
  if (!allowed.includes(status)) {
    throw new Error(
      `Expected HTTP status ${allowed.join(' or ')}, got ${status}. Body: ${JSON.stringify(body)}`,
    );
  }
  if (!body || typeof body !== 'object' || Array.isArray(body)) {
    throw new Error(`Expected RFC 9457 Problem Details JSON object, got: ${JSON.stringify(body)}`);
  }
  const obj = body as Record<string, unknown>;
  if (typeof obj.code !== 'string' || obj.code.trim().length === 0) {
    throw new Error(`Problem Details missing non-empty string 'code': ${JSON.stringify(body)}`);
  }
  const msg = typeof obj.message === 'string' ? obj.message : obj.detail;
  if (typeof msg !== 'string' || msg.trim().length === 0) {
    throw new Error(
      `Problem Details missing non-empty string 'message' (or 'detail'): ${JSON.stringify(body)}`,
    );
  }
  const reqId = typeof obj.request_id === 'string' ? obj.request_id : obj.trace_id;
  if (typeof reqId !== 'string' || reqId.trim().length === 0) {
    throw new Error(
      `Problem Details missing non-empty string 'request_id' (or 'trace_id'): ${JSON.stringify(body)}`,
    );
  }
  if (typeof obj.status === 'number' && obj.status !== status) {
    throw new Error(
      `Problem Details 'status' (${obj.status}) does not match HTTP status (${status})`,
    );
  }
  if (expectedCode && obj.code !== expectedCode) {
    throw new Error(
      `Expected Problem Details code '${expectedCode}', got '${obj.code}' (${JSON.stringify(body)})`,
    );
  }
}
