import { describe, expect, it, vi } from "vitest";

import {
  consumeSseResponse,
  parseSsePayload,
  SseIdleTimeoutError,
  yieldToEventLoop,
} from "@/api/runtime/sse";

function createSseResponse(chunks: string[]) {
  const encoder = new TextEncoder();
  return new Response(
    new ReadableStream<Uint8Array>({
      start(controller) {
        for (const chunk of chunks) {
          controller.enqueue(encoder.encode(chunk));
        }
        controller.close();
      },
    }),
    {
      headers: {
        "Content-Type": "text/event-stream",
      },
      status: 200,
    },
  );
}

describe("runtime sse helpers", () => {
  it.each([
    { work: 0, expected: ["result", "done", "commit"] },
    { work: 10, expected: ["result", "commit", "done"] },
  ])("only yields between adjacent events after exhausting the processing budget ($work ms)", async ({ work, expected }) => {
    const order: string[] = [];
    let elapsed = 0;
    const now = vi.spyOn(performance, "now").mockImplementation(() => elapsed);
    try {
      await consumeSseResponse(
        createSseResponse(['event: result\ndata: {}\n\nevent: done\ndata: {}\n\n']),
        {
          onEvent(name) {
            order.push(name);
            if (name === "result") {
              elapsed += work;
              queueMicrotask(() => order.push("commit"));
            }
          },
        },
      );
      expect(order).toEqual(expected);
    } finally {
      now.mockRestore();
    }
  });

  it("parses multiline JSON payloads and falls back to raw text", () => {
    expect(parseSsePayload(['{"ok":true}', '"extra"'])).toEqual({
      raw: '{"ok":true}\n"extra"',
    });
    expect(parseSsePayload(["plain-text"])).toEqual({
      raw: "plain-text",
    });
    expect(parseSsePayload([])).toBeNull();
  });

  it("consumes chunked SSE messages and emits parsed events", async () => {
    const onEvent = vi.fn<(eventName: string, payload: Record<string, unknown>) => void>();
    const onOpen = vi.fn();
    const onClose = vi.fn();

    await consumeSseResponse(
      createSseResponse([
        'event: meta\ndata: {"session_id":"s-1"}\n\n',
        'event: chunk\ndata: {"type":"text","content":"hel',
        'lo"}\n\n',
        ": keep-alive\n",
        'event: error\ndata: {"error":"boom"}\n\n',
      ]),
      {
        onClose,
        onEvent,
        onOpen,
      },
    );

    expect(onOpen).toHaveBeenCalledOnce();
    expect(onClose).toHaveBeenCalledOnce();
    expect(onEvent.mock.calls).toEqual([
      ["meta", { session_id: "s-1" }],
      ["chunk", { type: "text", content: "hello" }],
      ["error", { error: "boom" }],
    ]);
  });

  // Batch 1 起服务端在持久化帧首写 `id: <seq>`（真实持久化游标；wire-only 帧
  // 不写，见 `handler.go` 的 writeSSEEventFrame），Batch 3/4 还可能出现 `retry:`。
  // 兼容契约：解析器只认 `:`/`event:`/`data:`，其余行静默忽略——既不报错，也不
  // 产生多余事件（未升级的前端可以安全接住新服务端）。
  it("忽略 `id:`/`retry:` 行：不报错、不产生多余事件", async () => {
    const onEvent = vi.fn<
      (eventName: string, payload: Record<string, unknown>) => void
    >();

    await consumeSseResponse(
      createSseResponse([
        'id: 41\nevent: meta\ndata: {"session_id":"s-1"}\n\n',
        "retry: 3000\n: keep-alive\n\n",
        'id: 42\nevent: chunk\ndata: {"type":"text","content":"hi"}\n\n',
      ]),
      { onEvent },
    );

    expect(onEvent.mock.calls).toEqual([
      ["meta", { session_id: "s-1" }],
      ["chunk", { type: "text", content: "hi" }],
    ]);
  });

  // 故障现场：半开连接不会让 fetch 报错，`reader.read()` 可以永远挂着
  // （CDP 网络层只到达 13 字节、页面侧消费 21 字节，UI 永久停在
  // "Streaming output…"）。看门狗必须把「连着但没数据」变成可处理的错误。
  it("静默超过 idleTimeoutMs：取消底层连接并抛 SseIdleTimeoutError", async () => {
    vi.useFakeTimers();
    try {
      const encoder = new TextEncoder();
      let cancelled = false;
      const response = new Response(
        new ReadableStream<Uint8Array>({
          start(controller) {
            controller.enqueue(encoder.encode(": open\n\n"));
            // 之后不再写入任何字节：模拟半开连接（不报错、不结束）。
          },
          cancel() {
            cancelled = true;
          },
        }),
        { headers: { "Content-Type": "text/event-stream" }, status: 200 },
      );
      const onEvent = vi.fn();

      const consumed = consumeSseResponse(response, {
        idleTimeoutMs: 45_000,
        onEvent,
      });
      const rejection = expect(consumed).rejects.toBeInstanceOf(
        SseIdleTimeoutError,
      );
      await vi.advanceTimersByTimeAsync(45_000);

      await rejection;
      expect(cancelled).toBe(true);
      expect(onEvent).not.toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
    }
  });

  // 生产故障（2026-09-18 现场）：半开连接上 `reader.cancel()` 与挂起的
  // `reader.read()` 双双不兑现——看门狗命中了，消费循环却停在 await 上，
  // 回合永不收尾、提交闸门永久关闭。兜底通道必须让消费直接以
  // SseIdleTimeoutError 失败，且 releaseLock 的异常不得将其掩盖。
  it("cancel 无法解除挂起读取时，兜底通道仍以 SseIdleTimeoutError 收尾", async () => {
    vi.useFakeTimers();
    try {
      let cancelled = 0;
      const never = new Promise<never>(() => {});
      const response = {
        body: {
          getReader: () => ({
            read: () => never,
            cancel: () => {
              cancelled += 1;
              return new Promise<void>(() => {});
            },
            releaseLock: () => {
              throw new TypeError("pending read requests");
            },
          }),
        },
      } as unknown as Response;
      const onEvent = vi.fn();
      const onClose = vi.fn();

      const consumed = consumeSseResponse(response, {
        idleTimeoutMs: 45_000,
        onClose,
        onEvent,
      });
      const rejection = expect(consumed).rejects.toBeInstanceOf(
        SseIdleTimeoutError,
      );
      await vi.advanceTimersByTimeAsync(45_000);

      await rejection;
      expect(cancelled).toBe(1);
      expect(onClose).toHaveBeenCalledTimes(1);
      expect(onEvent).not.toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
    }
  });

  // 反向约束：注释帧（服务端每 15s 一行 `: keepalive`）同样是存活证据，
  // 空闲会话（after == latest_seq）只有 keepalive，不能被误判成死连接。
  it("keepalive 注释帧重置看门狗：空闲长连接不被误判", async () => {
    vi.useFakeTimers();
    try {
      const encoder = new TextEncoder();
      let ticks = 0;
      const response = new Response(
        new ReadableStream<Uint8Array>({
          start(controller) {
            controller.enqueue(encoder.encode(": open\n\n"));
            const timer = setInterval(() => {
              ticks += 1;
              controller.enqueue(encoder.encode(": keepalive\n\n"));
              if (ticks >= 5) {
                clearInterval(timer);
                controller.close();
              }
            }, 10_000);
          },
        }),
        { headers: { "Content-Type": "text/event-stream" }, status: 200 },
      );
      const onEvent = vi.fn();

      const consumed = consumeSseResponse(response, {
        idleTimeoutMs: 45_000,
        onEvent,
      });
      await vi.advanceTimersByTimeAsync(50_000);

      await expect(consumed).resolves.toBeUndefined();
      expect(onEvent).not.toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
    }
  });

  // 并发正确性（2026-09-18 现场）：多个 SSE 消费循环（前台 runtime / 后台
  // runtime / chat）共享单例 MessageChannel 让出通道。旧实现每次调用覆写
  // `port1.onmessage`，后一次调用顶掉前一次的 resolve——先调用者永久停在
  // await（字节仍在到达，UI 静默停更）。回归锁：并发让出必须全部被唤醒。
  it("并发 yieldToEventLoop：所有等待者都被唤醒，无丢唤醒", async () => {
    const settled: number[] = [];
    await Promise.all([
      yieldToEventLoop().then(() => settled.push(1)),
      yieldToEventLoop().then(() => settled.push(2)),
      yieldToEventLoop().then(() => settled.push(3)),
    ]);
    expect(settled.sort((a, b) => a - b)).toEqual([1, 2, 3]);
  });

  // 让出通道必须可重入复用：顺序调用（前一次已兑现后再次调用）同样收敛，
  // 避免「一次性通道」类修复引入第二种挂起。
  it("yieldToEventLoop 顺序复用：跨多轮让出始终兑现", async () => {
    for (let round = 0; round < 3; round += 1) {
      await expect(yieldToEventLoop()).resolves.toBeUndefined();
    }
  });
});
