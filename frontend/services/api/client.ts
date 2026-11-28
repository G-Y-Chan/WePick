// Go server endpoint
export const API_BASE_URL = process.env.EXPO_PUBLIC_API_BASE_URL || "http://localhost:8090";

export function wsBaseUrlFromHttp(httpBase: string) {
  // http:// -> ws://, https:// -> wss://
  return httpBase.replace(/^http/, "ws");
}

export const WS_BASE_URL = wsBaseUrlFromHttp(API_BASE_URL);

async function request<T>(path: string, options: RequestInit = {}): Promise<T> {
  const res = await fetch(`${API_BASE_URL}${path}`, {
    ...options,
    headers: {
      "Content-Type": "application/json",
      "ngrok-skip-browser-warning": "true",
      ...(options.headers || {}),
    },
  });

  const text = await res.text();

  if (!res.ok) {
    let errorMessage = `Request failed with status ${res.status}`;
    try {
      const errorData: unknown = JSON.parse(text);
      if (errorData !== null && typeof errorData === "object") {
        const { Body, Message } = errorData as Record<string, unknown>;
        if (typeof Body === "string" && Body.trim()) {
          errorMessage = Body;
        } else if (typeof Message === "string" && Message.trim()) {
          errorMessage = Message;
        }
      }
    } catch {
      // Render can return an HTML error page; keep that out of the error screen.
      const plainText = text.trim();
      if (plainText && !plainText.startsWith("<")) {
        errorMessage = plainText.slice(0, 500);
      }
    }
    throw new Error(errorMessage);
  }

  if (!text.trim()) {
    throw new Error(`Server returned an empty response (status ${res.status})`);
  }

  let data: unknown;
  try {
    data = JSON.parse(text);
  } catch {
    throw new Error(`Server returned an invalid JSON response (status ${res.status})`);
  }

  // All API endpoints return objects. Reject null before callers read Body/Cards.
  if (data === null || typeof data !== "object" || Array.isArray(data)) {
    throw new Error(`Server returned an invalid response (status ${res.status})`);
  }

  return data as T;
}

export const api = {
  get: <T>(path: string) => request<T>(path),
  post: <T>(path: string, body?: unknown) =>
    request<T>(path, {
      method: "POST",
      body: body !== undefined ? JSON.stringify(body) : undefined,
    }),
};
