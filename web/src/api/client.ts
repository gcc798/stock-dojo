/** 统一后端接口错误封装，保留 HTTP 状态码与服务端可读提示。 */
export class APIError extends Error {
  readonly status: number;

  constructor(status: number, message: string) {
    super(message);
    this.name = "APIError";
    this.status = status;
  }
}

/** 从失败响应中尽量提取服务端 JSON 的 error 字段，解析失败时回退默认提示。 */
export async function readAPIError(res: Response, fallback: string): Promise<string> {
  try {
    const body = (await res.json()) as { error?: unknown };
    if (typeof body?.error === "string" && body.error.trim()) {
      return body.error.trim();
    }
  } catch {
    // 非 JSON 响应直接回退默认提示
  }
  return `${fallback}（HTTP ${res.status}）`;
}

/** 统一 JSON 请求封装，负责检查状态码与透传 AbortSignal。 */
export async function fetchJSON<T>(url: string, init?: RequestInit, fallbackErr = "请求失败"): Promise<T> {
  const res = await fetch(url, init);
  if (!res.ok) {
    throw new APIError(res.status, await readAPIError(res, fallbackErr));
  }
  return (await res.json()) as T;
}
