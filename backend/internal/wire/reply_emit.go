// 由上游已核验的文本、工具和计数生成客户端 SSE。事件只追加，不重写已发送的文字。
// 跨协议时先完成每个工具的参数校验，再按顺序发出完整调用，避免并行分片交错执行。
package wire

import "encoding/json"

// eventWriter 在一个输入帧生成多个输出事件时保留首个写入错误，断连后不再追加任何帧。
type eventWriter struct {
	reply *Reply
	emit  Emit
	err   error
}

// send 只允许固定事件名。Responses 事件按客户端实际看到的顺序重新编号。
func (w *eventWriter) send(name string, v object) {
	if w.err != nil {
		return
	}
	if name != "" {
		v["type"] = name
	}
	if w.reply.client == Responses {
		v["sequence_number"] = w.reply.sequence
		w.reply.sequence++
	}
	data, err := json.Marshal(v)
	if err == nil {
		err = w.emit(name, data)
	}
	w.err = err
}

// chat 以固定响应 ID 发送单候选分片。空 choices 只出现在计量尾帧。
func (w *eventWriter) chat(delta object, stop any) {
	r := w.reply
	payload := object{"object": "chat.completion.chunk", "id": "chatcmpl-" + r.id, "created": r.created, "model": r.model}
	if delta == nil {
		payload["choices"] = []object{}
		payload["usage"] = r.Usage.usageFields(Chat)
	} else {
		payload["choices"] = []object{{"index": 0, "delta": delta, "finish_reason": stop}}
		payload["usage"] = nil
	}
	w.send("", payload)
}

// start 在首段真实内容到达时构建开始事件。仅工具响应不预先插入一个空文本块。
func (w *eventWriter) start(text bool) {
	r := w.reply
	if !r.started {
		r.started = true
		switch r.client {
		case Chat:
			w.chat(object{"role": "assistant", "content": ""}, nil)
		case Messages:
			w.send("message_start", object{"message": r.messageBody(false)})
		case Responses:
			w.send("response.created", object{"response": r.responseBody(false)})
			w.send("response.in_progress", object{"response": r.responseBody(false)})
		}
	}
	if !text || r.textOpen {
		return
	}
	r.textOpen = true
	switch r.client {
	case Messages:
		w.send("content_block_start", object{"index": 0, "content_block": object{"type": "text", "text": ""}})
	case Responses:
		w.send("response.output_item.added", object{"output_index": 0, "item": r.textItem(false)})
		w.send("response.content_part.added", object{"item_id": "msg_" + r.id, "output_index": 0, "content_index": 0, "part": textPart("")})
	}
}

// addText 对流式请求在每个增量到达时同步写出。普通 JSON 只聚合，原生 Chat 和
// Messages 流由 Event 直接转发，无需额外留存整条正文。Responses 仍要核对最终快照。
func (r *Reply) addText(delta string, out Emit) error {
	if delta == "" || out != nil && r.client == r.up && (r.up == Chat || r.up == Messages) {
		return nil
	}
	r.text.WriteString(delta)
	return r.emitText(delta, out)
}

// emitText 可在验收最终快照后补发尾段，写入失败也不撤销已取得的终态计数。
func (r *Reply) emitText(delta string, out Emit) error {
	if out == nil || r.client == r.up || delta == "" {
		return nil
	}
	w := eventWriter{reply: r, emit: out}
	w.start(true)
	switch r.client {
	case Chat:
		w.chat(object{"content": delta}, nil)
	case Messages:
		w.send("content_block_delta", object{"index": 0, "delta": object{"type": "text_delta", "text": delta}})
	case Responses:
		w.send("response.output_text.delta", object{"item_id": "msg_" + r.id, "output_index": 0, "content_index": 0, "delta": delta, "logprobs": []string{}})
	}
	return w.err
}

// end 只在上游协议确认完成后发送正常结束标记。缺失计量时不合成虚假的最终 0 Token。
func (r *Reply) end(out Emit) error {
	w := eventWriter{reply: r, emit: out}
	w.start(r.text.Len() > 0 || len(r.calls) == 0)
	offset := 0
	if r.textOpen {
		offset = 1
		switch r.client {
		case Messages:
			w.send("content_block_stop", object{"index": 0})
		case Responses:
			w.send("response.output_text.done", object{"item_id": "msg_" + r.id, "output_index": 0, "content_index": 0, "text": r.text.String(), "logprobs": []string{}})
			w.send("response.content_part.done", object{"item_id": "msg_" + r.id, "output_index": 0, "content_index": 0, "part": textPart(r.text.String())})
			w.send("response.output_item.done", object{"output_index": 0, "item": r.textItem(true)})
		}
	}
	for i, c := range r.tools() {
		index := i + offset
		switch r.client {
		case Chat:
			w.chat(object{"tool_calls": []object{chatTool(c, i)}}, nil)
		case Messages:
			w.send("content_block_start", object{"index": index, "content_block": object{"type": "tool_use", "id": c.id, "name": c.name, "input": object{}}})
			w.send("content_block_delta", object{"index": index, "delta": object{"type": "input_json_delta", "partial_json": c.args.String()}})
			w.send("content_block_stop", object{"index": index})
		case Responses:
			added := r.responseItem(c, i, false)
			w.send("response.output_item.added", object{"output_index": index, "item": added})
			w.send("response.function_call_arguments.delta", object{"item_id": added["id"], "output_index": index, "delta": c.args.String()})
			w.send("response.function_call_arguments.done", object{"item_id": added["id"], "output_index": index, "name": c.name, "arguments": c.args.String()})
			w.send("response.output_item.done", object{"output_index": index, "item": r.responseItem(c, i, true)})
		}
	}
	switch r.client {
	case Chat:
		w.chat(object{}, r.stop)
		if r.Usage != nil {
			w.chat(nil, nil)
		}
		if w.err == nil {
			w.err = out("", []byte("[DONE]"))
		}
	case Messages:
		delta := object{"delta": object{"stop_reason": r.messagesStop(), "stop_sequence": nil}}
		if r.Usage != nil {
			delta["usage"] = r.Usage.usageFields(Messages)
		}
		w.send("message_delta", delta)
		w.send("message_stop", object{})
	case Responses:
		name := "response.completed"
		if r.Limited {
			name = "response.incomplete"
		}
		w.send(name, object{"response": r.responseBody(true)})
	}
	return w.err
}
