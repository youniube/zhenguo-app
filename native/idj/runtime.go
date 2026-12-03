package idj

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
)

//go:embed quickjs.wasm
var quickJS []byte

//go:embed host.js
var bootstrap string

const resultLimit = 4 << 20

type Host func(context.Context, string, json.RawMessage) (any, error)

type hostKey struct{}

type sandbox struct {
	ctx context.Context
	mod api.Module
}

type quickJSRuntime struct {
	runtime wazero.Runtime
	program wazero.CompiledModule
}

var loadRuntime = sync.OnceValues(func() (quickJSRuntime, error) {
	var engine quickJSRuntime
	ctx := context.Background()
	config := wazero.NewRuntimeConfig().WithMemoryLimitPages(1024).WithCloseOnContextDone(true)
	runtime := wazero.NewRuntimeWithConfig(ctx, config)
	defer func() {
		if engine.runtime == nil {
			_ = runtime.Close(ctx)
		}
	}()
	if _, err := wasi_snapshot_preview1.Instantiate(ctx, runtime); err != nil {
		return engine, err
	}
	_, err := runtime.NewHostModuleBuilder("env").
		NewFunctionBuilder().WithFunc(dispatch).Export("host_call").
		NewFunctionBuilder().WithFunc(func() uint32 { return 0 }).Export("host_interrupt").
		NewFunctionBuilder().WithFunc(func(uint32, uint32) uint32 { return 0 }).Export("host_get_timezone_offset").
		NewFunctionBuilder().WithFunc(func(uint32, uint32, uint32) {}).Export("host_promise_rejection").
		NewFunctionBuilder().WithFunc(func(uint32, uint32) uint32 { return 0 }).Export("host_module_load").
		NewFunctionBuilder().WithFunc(func(uint32, uint32) uint32 { return 0 }).Export("host_module_normalize").
		Instantiate(ctx)
	if err != nil {
		return engine, err
	}
	program, err := runtime.CompileModule(ctx, quickJS)
	if err != nil {
		return engine, err
	}
	engine.runtime, engine.program = runtime, program
	return engine, nil
})

func Invoke(ctx context.Context, script, action string, args any, host Host, result any) error {
	engine, err := loadRuntime()
	if err != nil {
		return fmt.Errorf("i短剧插件环境初始化失败: %w", err)
	}
	ctx = context.WithValue(ctx, hostKey{}, host)
	mod, err := engine.runtime.InstantiateModule(ctx, engine.program, wazero.NewModuleConfig().
		WithName("").WithStartFunctions("_initialize").WithSysWalltime().WithSysNanotime())
	if err != nil {
		return err
	}
	defer mod.Close(context.Background())
	vm := sandbox{ctx: ctx, mod: mod}
	if code, err := vm.call("qjs_init"); err != nil || code != 0 {
		return errors.New("i短剧插件环境初始化失败")
	}
	if _, err := vm.call("qjs_set_memory_limit", 32<<20); err != nil {
		return err
	}
	name, err := vm.put("__idjHost")
	if err != nil {
		return err
	}
	fn, err := vm.call("qjs_new_host_function", name, uint32(len("__idjHost")), 2)
	if err != nil {
		return err
	}
	if err := vm.setGlobal(name, fn); err != nil {
		return err
	}
	if _, err := vm.eval("host.js", bootstrap, 0); err != nil {
		return err
	}
	exports, err := vm.eval("plugin.js", script, 1)
	if err != nil {
		return err
	}
	name, err = vm.put("__idjModule")
	if err != nil {
		return err
	}
	if err := vm.setGlobal(name, exports); err != nil {
		return err
	}
	actionJSON, _ := json.Marshal(action)
	body, err := json.Marshal(args)
	if err != nil {
		return err
	}
	value, err := vm.eval("request.js", "globalThis.__idjInvoke("+string(actionJSON)+","+string(body)+")", 0)
	if err != nil {
		return err
	}
	if result == nil {
		return nil
	}
	data, err := vm.string(value, resultLimit)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(data), result); err != nil {
		return errors.New("i短剧插件返回的数据格式无效")
	}
	return nil
}

func (vm sandbox) call(name string, args ...uint32) (uint32, error) {
	params := make([]uint64, len(args))
	for i, arg := range args {
		params[i] = uint64(arg)
	}
	values, err := vm.mod.ExportedFunction(name).Call(vm.ctx, params...)
	if err != nil {
		if vm.ctx.Err() != nil {
			return 0, vm.ctx.Err()
		}
		return 0, errors.New("i短剧插件运行中止")
	}
	if len(values) == 0 {
		return 0, nil
	}
	return uint32(values[0]), nil
}

func (vm sandbox) put(value string) (uint32, error) {
	ptr, err := vm.call("wasm_malloc", uint32(len(value)+1))
	if err != nil {
		return 0, err
	}
	if ptr == 0 || !vm.mod.Memory().WriteString(ptr, value+"\x00") {
		return 0, errors.New("i短剧插件内存不足")
	}
	return ptr, nil
}

func (vm sandbox) string(value, maxBytes uint32) (string, error) {
	sizePtr, err := vm.call("wasm_malloc", 4)
	if err != nil || sizePtr == 0 {
		return "", errors.New("i短剧插件内存不足")
	}
	defer vm.call("wasm_free", sizePtr)
	ptr, err := vm.call("qjs_get_string_len", value, sizePtr)
	if err != nil || ptr == 0 {
		return "", errors.New("i短剧插件文本无效")
	}
	defer vm.call("qjs_free_cstring", ptr)
	size, ok := vm.mod.Memory().ReadUint32Le(sizePtr)
	if !ok || size > maxBytes {
		return "", errors.New("i短剧插件数据过大")
	}
	data, ok := vm.mod.Memory().Read(ptr, size)
	if !ok {
		return "", errors.New("i短剧插件数据无效")
	}
	return strings.ToValidUTF8(string(data), "\ufffd"), nil
}

func (vm sandbox) setGlobal(name, value uint32) error {
	if value == 0 {
		return errors.New("i短剧插件内存不足")
	}
	global, err := vm.call("qjs_get_global")
	if err != nil {
		return err
	}
	defer vm.call("qjs_free_value", global)
	defer vm.call("qjs_free_value", value)
	defer vm.call("wasm_free", name)
	result, err := vm.call("qjs_set_prop_string", global, name, value)
	if err == nil && int32(result) < 0 {
		err = errors.New("i短剧插件无法注册入口")
	}
	return err
}

func (vm sandbox) exception(value uint32) error {
	message, err := vm.string(value, 1024)
	if err != nil || message == "" {
		return errors.New("i短剧插件执行失败")
	}
	return fmt.Errorf("i短剧插件执行失败：%s", message)
}

func (vm sandbox) eval(filename, code string, flags uint32) (uint32, error) {
	source, err := vm.put(code)
	if err != nil {
		return 0, err
	}
	file, err := vm.put(filename)
	if err != nil {
		return 0, err
	}
	value, err := vm.call("qjs_eval", source, uint32(len(code)), file, flags)
	if err != nil {
		return 0, err
	}
	_, _ = vm.call("wasm_free", source)
	_, _ = vm.call("wasm_free", file)
	if value == 0 {
		return 0, errors.New("i短剧插件内存不足")
	}
	if failed, err := vm.call("qjs_is_exception", value); err != nil || failed != 0 {
		if err != nil {
			return 0, err
		}
		exception, err := vm.call("qjs_get_exception")
		if err != nil || exception == 0 {
			return 0, errors.New("i短剧插件执行失败")
		}
		return 0, vm.exception(exception)
	}
	promise, err := vm.call("qjs_is_promise", value)
	if err != nil || promise == 0 {
		return value, err
	}
	defer vm.call("qjs_free_value", value)
	for {
		state, err := vm.call("qjs_promise_state", value)
		if err != nil {
			return 0, err
		}
		if state != 0 {
			resolved, err := vm.call("qjs_promise_result", value)
			if err != nil || resolved == 0 {
				return 0, errors.New("i短剧插件没有返回结果")
			}
			if state != 1 {
				return 0, vm.exception(resolved)
			}
			return resolved, nil
		}
		jobs, err := vm.call("qjs_execute_pending_job")
		if err != nil {
			return 0, err
		}
		if int32(jobs) <= 0 {
			return 0, errors.New("i短剧插件未完成异步操作")
		}
	}
}

func dispatch(ctx context.Context, mod api.Module, _, _, _, argc, argv uint32) uint32 {
	vm := sandbox{ctx: ctx, mod: mod}
	operation, opOK := mod.Memory().ReadUint32Le(argv)
	input, inputOK := mod.Memory().ReadUint32Le(argv + 4)
	if argc != 2 || !opOK || !inputOK {
		return vm.hostResult(nil, errors.New("无效的插件调用"))
	}
	for _, arg := range []uint32{operation, input} {
		if yes, err := vm.call("qjs_is_string", arg); err != nil || yes == 0 {
			return vm.hostResult(nil, errors.New("无效的插件参数"))
		}
	}
	op, opErr := vm.string(operation, 128)
	data, dataErr := vm.string(input, resultLimit)
	host, _ := ctx.Value(hostKey{}).(Host)
	if opErr != nil || dataErr != nil || host == nil || !json.Valid([]byte(data)) {
		return vm.hostResult(nil, errors.New("插件宿主能力不可用"))
	}
	result, err := host(ctx, op, json.RawMessage(data))
	return vm.hostResult(result, err)
}

func (vm sandbox) hostResult(result any, failure error) uint32 {
	payload := map[string]any{"result": result}
	if failure != nil {
		payload = map[string]any{"error": failure.Error()}
	}
	data, err := json.Marshal(payload)
	if err != nil || len(data) > resultLimit {
		data = []byte(`{"error":"插件宿主响应过大"}`)
	}
	ptr, err := vm.put(string(data))
	if err != nil {
		return 0
	}
	defer vm.call("wasm_free", ptr)
	value, _ := vm.call("qjs_new_string", ptr, uint32(len(data)))
	return value
}
