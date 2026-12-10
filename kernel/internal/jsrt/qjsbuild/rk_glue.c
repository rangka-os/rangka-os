/*
 * rk_glue.c: rangka's WASI entry points around quickjs-ng (contract 0108, amendment A1).
 *
 * Unity build: this file includes quickjs.c so it can reach the context's eval hook
 * (ctx->eval_internal) and seed Math.random. quickjs-libc.c (qjs:std, qjs:os, qjs:bjson)
 * is not compiled at all, and no module loader is set, so import() has nothing to load.
 *
 * The realm never has eval: the context is created without JS_AddIntrinsicEval, so
 * eval(), indirect eval, new Function and every function-kind constructor throw
 * "eval is not supported". The host's script is compiled by rk_run itself, which turns
 * the hook on for that one JS_Eval(COMPILE_ONLY) call (no user code runs while it is on)
 * and off again before the compiled code runs.
 *
 * Host imports (module "env"):
 *   rk_interrupt() -> i32          polled by JS_SetInterruptHandler; 1 ends the run, uncatchably
 *   rk_host_call(op, ptr, len) -> i32
 *                                  op is one rk.* (or form.*) function, numbered in the enum below;
 *                                  payload is a JSON array of the call's arguments, as given.
 *                                  Returns n >= 0: a JSON reply of n bytes is pending;
 *                                  n < 0: an error message of -n bytes is pending.
 *   rk_host_take(dst)              copies the pending reply to dst (dst 0 drops it)
 *
 * Native work. quickjs-ng polls the interrupt handler only from bytecode and the regexp
 * engine, so a long loop inside a built-in (a naive string search, JSON.stringify's cycle
 * check, a join over a huge sparse array) would not reach it for a long time; wazero's
 * context check is the hard backstop behind it (kernel/internal/jsrt). rk-hooks.patch charges that work to rk_work(); every RK_WORK_QUANTUM units it polls
 * the host. Once the run is interrupted, string searches report a mismatch, slow-path
 * index access throws the uncatchable error, and the allocator refuses memory, so the
 * built-in unwinds and the next bytecode poll ends the run.
 *
 * Realms (rk_init's mode). The server realm (mode 0) has every rk.* call of contract 0108 §3; the form
 * realm (mode 1) has only the calls shared with the server plus form.*. Both come from the same build, so a
 * runs: [form, server] script meets the same engine on both sides.
 *
 * Exports: rk_init, rk_run, rk_check, rk_malloc_size, rk_malloc_limit, rk_oom_heap_size, malloc, free.
 */
#include "quickjs.c"

#define RK_IMPORT(name) __attribute__((import_module("env"), import_name(#name)))
#define RK_EXPORT(name) __attribute__((export_name(#name)))

RK_IMPORT(rk_interrupt) int32_t rk_interrupt(void);
RK_IMPORT(rk_host_call) int32_t rk_host_call(int32_t op, const char *p, int32_t n);
RK_IMPORT(rk_host_take) void rk_host_take(char *dst);

extern unsigned char __heap_base;

/* Must match -Wl,-z,stack-size in build.sh. The stack is first in linear memory
   (--stack-first), so an overflow past the JS check traps instead of overwriting data.
   The JS limit (stack size minus the margin, 256 KiB) is about 800 JS frames. It is set
   below what a browser's native stack holds (a Chromium Worker runs out near 1,200 frames
   of this build, the page thread near 1,600), so deep recursion throws the same catchable
   RangeError in the form as on the server. */
#ifndef RK_STACK_SIZE
#define RK_STACK_SIZE (384 * 1024)
#endif
#define RK_STACK_MARGIN (128 * 1024)    /* C frames between two JS stack checks */
#define RK_HEAP_SLACK (1024 * 1024)     /* dlmalloc metadata and fragmentation */

enum { RK_OK = 0, RK_UNDEFINED = 1, RK_THREW = 2, RK_INTERRUPTED = 3, RK_OOM = 4, RK_INTERNAL = 5 };
/* Host call numbers; the Go host (kernel/internal/jsrt) and the browser host share them. */
enum {
    OP_GET = 1, OP_FIND = 2, OP_LOG = 3, OP_CREATE = 4, OP_UPDATE = 5, OP_TRANSITION = 6, OP_NOTIFY = 7,
    OP_CONNECTOR = 8, OP_NOW = 9, OP_USER = 10, OP_ORG = 11, OP_TZ = 12,
    OP_FORM_SET = 21, OP_FORM_HIDE = 22, OP_FORM_REQUIRE = 23, OP_FORM_READONLY = 24, OP_FORM_OPTIONS = 25,
    OP_FORM_MESSAGE = 26
};
enum { RK_MODE_SERVER = 0, RK_MODE_FORM = 1 };

/* Read by the host after rk_run: [0] result JSON or error message, [1] error stack. */
typedef struct {
    uint32_t p0, n0;
    uint32_t p1, n1;
    int32_t line;    /* lineNumber of the error, 0 when absent */
} rk_out_t;

static JSRuntime *rk_rt;
static JSContext *rk_ctx;
static JSValue rk_error_ctor; /* the realm's own Error, captured before user code runs */
static int rk_oom_hit;
static int rk_interrupted;
int rk_in_throw;

#define RK_WORK_QUANTUM (1 << 20)
static int64_t rk_work_left = RK_WORK_QUANTUM;
static rk_out_t rk_out;

static uint32_t rk_oom_heap; /* JS heap in use at the first out-of-memory */

void rk_on_oom(void)
{
    if (!rk_oom_hit && rk_rt)
        rk_oom_heap = (uint32_t)rk_rt->malloc_state.malloc_size;
    rk_oom_hit = 1;
}

static int rk_poll(void)
{
    if (rk_interrupted)
        return 1;
    rk_work_left = RK_WORK_QUANTUM;
    if (rk_interrupt() == 0)
        return 0;
    rk_interrupted = 1;
    if (rk_ctx)
        rk_ctx->interrupt_counter = 0; /* the next bytecode poll throws */
    return 1;
}

static int rk_interrupt_handler(JSContext *ctx, void *opaque)
{
    (void)ctx; (void)opaque;
    return rk_poll();
}

int rk_work(size_t n)
{
    if (rk_interrupted)
        return 1;
    rk_work_left -= n > RK_WORK_QUANTUM ? RK_WORK_QUANTUM : (int64_t)n;
    if (rk_work_left > 0)
        return 0;
    return rk_poll();
}

int rk_alloc_denied(size_t n)
{
    if (rk_in_throw)
        return 0;
    return rk_work(n / 64 + 1);
}

static JSValue rk_host(JSContext *ctx, int op, JSValueConst args)
{
    JSValue s = JS_JSONStringify(ctx, args, JS_UNDEFINED, JS_UNDEFINED);
    if (JS_IsException(s))
        return s;
    size_t len;
    const char *p = JS_ToCStringLen(ctx, &len, s);
    JS_FreeValue(ctx, s);
    if (!p)
        return JS_EXCEPTION;
    if (rk_interrupted) {
        JS_FreeCString(ctx, p);
        JS_ThrowInterrupted(ctx);
        return JS_EXCEPTION;
    }
    int32_t n = rk_host_call(op, p, (int32_t)len);
    JS_FreeCString(ctx, p);
    /* A host call can take long; if the request ended meanwhile, end the run here rather
       than hand the script an error it could catch and loop on. */
    if (rk_poll()) {
        rk_host_take(NULL);
        JS_ThrowInterrupted(ctx);
        return JS_EXCEPTION;
    }
    if (n == INT32_MIN) {
        rk_host_take(NULL);
        return JS_ThrowInternalError(ctx, "host reply too large");
    }
    size_t m = (size_t)(n < 0 ? -n : n);
    /* js_malloc counts toward JS_SetMemoryLimit, so a large rk.find hits the run's limit. */
    char *buf = js_malloc(ctx, m + 1);
    if (!buf) {
        rk_host_take(NULL);
        return JS_EXCEPTION;
    }
    rk_host_take(buf);
    buf[m] = '\0';
    JSValue r;
    if (n >= 0) {
        r = JS_ParseJSON(ctx, buf, m, "<host>");
    } else {
        JSValue msg = JS_NewStringLen(ctx, buf, m);
        if (JS_IsException(msg)) {
            r = msg;
        } else {
            JSValue e = JS_CallConstructor(ctx, rk_error_ctor, 1, (JSValueConst *)&msg);
            JS_FreeValue(ctx, msg);
            r = JS_IsException(e) ? e : JS_Throw(ctx, e);
        }
    }
    js_free(ctx, buf);
    return r;
}

static JSValue rk_args(JSContext *ctx, int n, JSValueConst *vals)
{
    JSValue a = JS_NewArray(ctx);
    if (JS_IsException(a))
        return a;
    for (int i = 0; i < n; i++) {
        if (JS_SetPropertyUint32(ctx, a, i, JS_DupValue(ctx, vals[i])) < 0) {
            JS_FreeValue(ctx, a);
            return JS_EXCEPTION;
        }
    }
    return a;
}

static JSValue rk_call_op(JSContext *ctx, int op, int n, JSValueConst *vals)
{
    JSValue a = rk_args(ctx, n, vals);
    if (JS_IsException(a))
        return a;
    JSValue r = rk_host(ctx, op, a);
    JS_FreeValue(ctx, a);
    return r;
}

/* rk.<call>(...args) and form.<call>(...args): the arguments as given, JSON-encoded, to host call `magic`.
   The host checks every argument; the glue only carries them. */
static JSValue js_rk_op(JSContext *ctx, JSValueConst this_val, int argc, JSValueConst *argv, int magic)
{
    (void)this_val;
    return rk_call_op(ctx, magic, argc, argv);
}

/* rk.log(...) and console.log(...): strings as they are, anything else as JSON, joined by
   spaces; a value JSON cannot show (undefined, a function) becomes "", as Array.join does. */
static JSValue js_rk_log(JSContext *ctx, JSValueConst this_val, int argc, JSValueConst *argv)
{
    StringBuffer b;
    if (string_buffer_init(ctx, &b, 0))
        return JS_EXCEPTION;
    for (int i = 0; i < argc; i++) {
        if (i > 0 && string_buffer_putc8(&b, ' '))
            goto fail;
        if (JS_IsString(argv[i])) {
            if (string_buffer_concat_value(&b, argv[i]))
                goto fail;
            continue;
        }
        JSValue s = JS_JSONStringify(ctx, argv[i], JS_UNDEFINED, JS_UNDEFINED);
        if (JS_IsException(s))
            goto fail;
        if (!JS_IsUndefined(s) && string_buffer_concat_value_free(&b, s))
            goto fail;
    }
    JSValue line = string_buffer_end(&b);
    if (JS_IsException(line))
        return line;
    JSValueConst v[1] = { line };
    JSValue r = rk_call_op(ctx, OP_LOG, 1, v);
    JS_FreeValue(ctx, line);
    if (JS_IsException(r))
        return r;
    JS_FreeValue(ctx, r);
    return JS_UNDEFINED;
fail:
    string_buffer_free(&b);
    return JS_EXCEPTION;
}

static int rk_define_frozen(JSContext *ctx, JSValueConst global, const char *name, JSValue obj)
{
    if (JS_IsException(obj) || JS_FreezeObject(ctx, obj) < 0) {
        JS_FreeValue(ctx, obj);
        return -1;
    }
    /* not writable, not configurable, not enumerable */
    return JS_DefinePropertyValueStr(ctx, global, name, obj, 0) < 0 ? -1 : 0;
}

static int rk_delete_global(JSContext *ctx, JSValueConst global, const char *name)
{
    JSAtom a = JS_NewAtom(ctx, name);
    if (a == JS_ATOM_NULL)
        return -1;
    int r = JS_DeleteProperty(ctx, global, a, 0);
    JS_FreeAtom(ctx, a);
    return r < 0 ? -1 : 0;
}

typedef struct { const char *name; int op; int len; } rk_fn_t;

static const rk_fn_t rk_server_fns[] = {
    { "get", OP_GET, 2 }, { "find", OP_FIND, 3 }, { "create", OP_CREATE, 2 }, { "update", OP_UPDATE, 3 },
    { "transition", OP_TRANSITION, 4 }, { "notify", OP_NOTIFY, 3 }, { "connector", OP_CONNECTOR, 3 },
    { "now", OP_NOW, 0 }, { "user", OP_USER, 0 }, { "org", OP_ORG, 0 }, { "tz", OP_TZ, 0 }, { NULL, 0, 0 }
};
static const rk_fn_t rk_form_fns[] = {
    { "get", OP_GET, 2 }, { "find", OP_FIND, 3 }, { "now", OP_NOW, 0 }, { "user", OP_USER, 0 },
    { "org", OP_ORG, 0 }, { "tz", OP_TZ, 0 }, { NULL, 0, 0 }
};
static const rk_fn_t rk_form_api[] = {
    { "set", OP_FORM_SET, 2 }, { "hide", OP_FORM_HIDE, 2 }, { "require", OP_FORM_REQUIRE, 2 },
    { "readonly", OP_FORM_READONLY, 2 }, { "options", OP_FORM_OPTIONS, 2 }, { "message", OP_FORM_MESSAGE, 2 },
    { NULL, 0, 0 }
};

static int rk_add_fns(JSContext *ctx, JSValueConst obj, const rk_fn_t *fns)
{
    for (; fns->name; fns++) {
        JSValue f = JS_NewCFunctionMagic(ctx, js_rk_op, fns->name, fns->len, JS_CFUNC_generic_magic, fns->op);
        if (JS_IsException(f) || JS_SetPropertyStr(ctx, obj, fns->name, f) < 0)
            return -1;
    }
    return 0;
}

/* rk_init sets up the runtime and the realm. mem_total is the instance's page limit in
   bytes; the JS heap limit is what is left after the stack, static data and slack. seed
   seeds Math.random (the host passes the run id or request time, so runs replay). mode
   picks the realm: RK_MODE_SERVER or RK_MODE_FORM.
   Returns the address of rk_out, or 0 on failure. */
RK_EXPORT(rk_init)
uint32_t rk_init(uint32_t mem_total, uint64_t seed, uint32_t mode)
{
    if (rk_rt)
        return 0;
    rk_rt = JS_NewRuntime();
    if (!rk_rt)
        return 0;
    size_t base = (size_t)&__heap_base + RK_HEAP_SLACK;
    size_t limit = mem_total > base + RK_HEAP_SLACK ? mem_total - base : RK_HEAP_SLACK;
    JS_SetMemoryLimit(rk_rt, limit);
    JS_SetMaxStackSize(rk_rt, RK_STACK_SIZE - RK_STACK_MARGIN);
    JS_UpdateStackTop(rk_rt);
    JS_SetInterruptHandler(rk_rt, rk_interrupt_handler, NULL);

    JSContext *ctx = JS_NewContextRaw(rk_rt);
    if (!ctx)
        return 0;
    /* JS_NewContext's list minus Eval, AToB and Performance; no DOMException. */
    if (JS_AddIntrinsicBaseObjects(ctx) || JS_AddIntrinsicDate(ctx) || JS_AddIntrinsicRegExp(ctx) ||
        JS_AddIntrinsicJSON(ctx) || JS_AddIntrinsicProxy(ctx) || JS_AddIntrinsicMapSet(ctx) ||
        JS_AddIntrinsicTypedArrays(ctx) || JS_AddIntrinsicPromise(ctx) || JS_AddIntrinsicWeakRef(ctx))
        return 0;
    ctx->random_state = seed ? seed : 1;
    rk_ctx = ctx;

    JSValue global = JS_GetGlobalObject(ctx);
    int bad = 0;
    rk_error_ctor = JS_GetPropertyStr(ctx, global, "Error");
    bad |= JS_IsException(rk_error_ctor);
    /* eval and Function would only throw; removing the names keeps the realm honest.
       queueMicrotask and SharedArrayBuffer have no use in a script (A1). */
    bad |= rk_delete_global(ctx, global, "eval");
    bad |= rk_delete_global(ctx, global, "Function");
    bad |= rk_delete_global(ctx, global, "queueMicrotask");
    bad |= rk_delete_global(ctx, global, "SharedArrayBuffer");

    if (mode != RK_MODE_SERVER && mode != RK_MODE_FORM)
        return 0;
    JSValue rk = JS_NewObject(ctx);
    if (!JS_IsException(rk)) {
        bad |= rk_add_fns(ctx, rk, mode == RK_MODE_SERVER ? rk_server_fns : rk_form_fns);
        JS_SetPropertyStr(ctx, rk, "log", JS_NewCFunction(ctx, js_rk_log, "log", 0));
    }
    bad |= rk_define_frozen(ctx, global, "rk", rk);
    if (mode == RK_MODE_FORM) {
        JSValue form = JS_NewObject(ctx);
        if (!JS_IsException(form))
            bad |= rk_add_fns(ctx, form, rk_form_api);
        bad |= rk_define_frozen(ctx, global, "form", form);
    }
    JSValue console = JS_NewObject(ctx);
    if (!JS_IsException(console))
        JS_SetPropertyStr(ctx, console, "log", JS_NewCFunction(ctx, js_rk_log, "log", 0));
    bad |= rk_define_frozen(ctx, global, "console", console);
    JS_FreeValue(ctx, global);
    if (bad || JS_HasException(ctx))
        return 0;
    return (uint32_t)(uintptr_t)&rk_out;
}

static void rk_set_out(JSContext *ctx, int which, JSValueConst v)
{
    size_t len = 0;
    const char *p = JS_ToCStringLen(ctx, &len, v);
    if (!p) {
        JS_FreeValue(ctx, JS_GetException(ctx));
        p = "", len = 0;
    }
    /* Kept until the instance is discarded; one run per instance. */
    if (which == 0)
        rk_out.p0 = (uint32_t)(uintptr_t)p, rk_out.n0 = (uint32_t)len;
    else
        rk_out.p1 = (uint32_t)(uintptr_t)p, rk_out.n1 = (uint32_t)len;
}

/* A property of the thrown value as a string, "" when absent or when reading it throws. */
static JSValue rk_exc_prop(JSContext *ctx, JSValueConst exc, const char *name)
{
    if (!JS_IsObject(exc))
        return JS_UNDEFINED;
    JSValue v = JS_GetPropertyStr(ctx, exc, name);
    if (JS_IsException(v)) {
        JS_FreeValue(ctx, JS_GetException(ctx));
        return JS_UNDEFINED;
    }
    return v;
}

static int rk_threw(JSContext *ctx)
{
    /* quickjs-ng makes every InternalError uncatchable, including out-of-memory and
       new InternalError() from a script, so the flags decide, not the error's class. */
    JSValue exc = JS_GetException(ctx);
    if (rk_interrupted) {
        JS_FreeValue(ctx, exc);
        return RK_INTERRUPTED;
    }
    if (rk_oom_hit) {
        JS_FreeValue(ctx, exc);
        return RK_OOM;
    }
    /* A built-in that failed without throwing (libunicode's normalize on an allocation
       failure, for one) leaves no pending exception. That is the engine's failure, not
       the script's, so it is never reported as a script error. */
    if (JS_IsUninitialized(exc))
        return RK_INTERNAL;
    /* message, else String(thrown value) */
    JSValue msg = rk_exc_prop(ctx, exc, "message");
    int empty = JS_IsUndefined(msg);
    if (!empty) {
        JSValue s = JS_ToString(ctx, msg);
        if (JS_IsException(s)) {
            JS_FreeValue(ctx, JS_GetException(ctx));
            empty = 1;
        } else {
            empty = JS_VALUE_GET_STRING(s)->len == 0;
            if (!empty)
                rk_set_out(ctx, 0, s);
        }
        JS_FreeValue(ctx, s);
    }
    JS_FreeValue(ctx, msg);
    if (empty)
        rk_set_out(ctx, 0, exc);
    JSValue stack = rk_exc_prop(ctx, exc, "stack");
    if (!JS_IsUndefined(stack))
        rk_set_out(ctx, 1, stack);
    JS_FreeValue(ctx, stack);
    JSValue ln = rk_exc_prop(ctx, exc, "lineNumber");
    int32_t line = 0;
    if (JS_IsNumber(ln) && JS_ToInt32(ctx, &line, ln) == 0)
        rk_out.line = line;
    JS_FreeValue(ctx, ln);
    JS_FreeValue(ctx, exc);
    if (rk_oom_hit) /* reading the error ran out of memory */
        return RK_OOM;
    return RK_THREW;
}

/* rk_compile compiles src as a strict global script named script.js, with the eval hook
   on for this one call only (no user code runs while it is on). */
static JSValue rk_compile(JSContext *ctx, const char *src, uint32_t src_len)
{
    ctx->eval_internal = __JS_EvalInternal;
    JSValue code = JS_Eval(ctx, src, src_len, "script.js",
                           JS_EVAL_TYPE_GLOBAL | JS_EVAL_FLAG_STRICT | JS_EVAL_FLAG_COMPILE_ONLY);
    ctx->eval_internal = NULL;
    return code;
}

/* rk_run compiles src as a strict global script named script.js, runs it, calls
   globalThis[fn](JSON.parse(arg), JSON.parse(ctx)), drains pending jobs and JSON-encodes
   the result with the engine's own JSON (a script that replaces JSON.stringify does not
   change it). buf holds "src\0fn\0arg\0ctx\0"; the lengths exclude the NULs. */
static int32_t rk_run1(char *buf, uint32_t src_len, uint32_t fn_len, uint32_t arg_len, uint32_t ctx_len)
{
    JSContext *ctx = rk_ctx;
    if (!ctx)
        return RK_INTERNAL;
    const char *src = buf, *fn = buf + src_len + 1, *arg = fn + fn_len + 1, *cjs = arg + arg_len + 1;
    if (src[src_len] || fn[fn_len] || arg[arg_len] || cjs[ctx_len])
        return RK_INTERNAL;
    JS_UpdateStackTop(rk_rt);
    memset(&rk_out, 0, sizeof(rk_out));

    JSValue code = rk_compile(ctx, src, src_len);
    if (JS_IsException(code))
        return rk_threw(ctx);
    JSValue v = JS_EvalFunction(ctx, code);
    if (JS_IsException(v))
        return rk_threw(ctx);
    JS_FreeValue(ctx, v);

    JSValue global = JS_GetGlobalObject(ctx);
    JSValue f = JS_GetPropertyStr(ctx, global, fn);
    JS_FreeValue(ctx, global);
    if (JS_IsException(f))
        return rk_threw(ctx);
    if (!JS_IsFunction(ctx, f)) {
        JS_FreeValue(ctx, f);
        JS_ThrowTypeError(ctx, "%s is not defined", fn);
        return rk_threw(ctx);
    }
    JSValue a[2];
    a[0] = JS_ParseJSON(ctx, arg, arg_len, "<arg>");
    if (JS_IsException(a[0])) {
        JS_FreeValue(ctx, f);
        return rk_threw(ctx);
    }
    a[1] = JS_ParseJSON(ctx, cjs, ctx_len, "<ctx>");
    if (JS_IsException(a[1])) {
        JS_FreeValue(ctx, f);
        JS_FreeValue(ctx, a[0]);
        return rk_threw(ctx);
    }
    JSValue r = JS_Call(ctx, f, JS_UNDEFINED, 2, (JSValueConst *)a);
    JS_FreeValue(ctx, f);
    JS_FreeValue(ctx, a[0]);
    JS_FreeValue(ctx, a[1]);
    if (JS_IsException(r))
        return rk_threw(ctx);
    for (;;) {
        JSContext *jc;
        int k = JS_ExecutePendingJob(rk_rt, &jc);
        if (k == 0)
            break;
        if (k < 0) {
            JS_FreeValue(ctx, r);
            return rk_threw(ctx);
        }
    }
    if (JS_IsUndefined(r))
        return RK_UNDEFINED;
    JSValue s = JS_JSONStringify(ctx, r, JS_UNDEFINED, JS_UNDEFINED);
    JS_FreeValue(ctx, r);
    if (JS_IsException(s))
        return rk_threw(ctx);
    if (JS_IsUndefined(s))
        return RK_UNDEFINED;
    rk_set_out(ctx, 0, s);
    JS_FreeValue(ctx, s);
    return RK_OK;
}

RK_EXPORT(rk_run)
int32_t rk_run(char *buf, uint32_t src_len, uint32_t fn_len, uint32_t arg_len, uint32_t ctx_len)
{
    int32_t st = rk_run1(buf, src_len, fn_len, arg_len, ctx_len);
    /* After an interrupt a hooked built-in may have returned a wrong value before the next
       poll; never hand that back as a result. A run that hit the memory limit and caught
       it fails closed too. */
    if (rk_interrupted)
        return RK_INTERRUPTED;
    if ((st == RK_OK || st == RK_UNDEFINED) && rk_oom_hit)
        return RK_OOM;
    return st;
}

RK_EXPORT(rk_malloc_size)
uint32_t rk_malloc_size(void) { return rk_rt ? (uint32_t)rk_rt->malloc_state.malloc_size : 0; }

RK_EXPORT(rk_oom_heap_size)
uint32_t rk_oom_heap_size(void) { return rk_oom_heap; }

RK_EXPORT(rk_malloc_limit)
uint32_t rk_malloc_limit(void) { return rk_rt ? (uint32_t)rk_rt->malloc_state.malloc_limit : 0; }

/* rk_check compiles src (buf holds "src\0") without running any of it: RK_OK, or RK_THREW
   with the SyntaxError's message, stack and line in rk_out. The validator corpus and the
   change-set preview use it to ask the engine itself whether a script parses. */
RK_EXPORT(rk_check)
int32_t rk_check(char *buf, uint32_t src_len)
{
    JSContext *ctx = rk_ctx;
    if (!ctx || buf[src_len])
        return RK_INTERNAL;
    JS_UpdateStackTop(rk_rt);
    memset(&rk_out, 0, sizeof(rk_out));
    JSValue code = rk_compile(ctx, buf, src_len);
    if (JS_IsException(code))
        return rk_threw(ctx);
    JS_FreeValue(ctx, code);
    if (rk_interrupted)
        return RK_INTERRUPTED;
    return RK_OK;
}
