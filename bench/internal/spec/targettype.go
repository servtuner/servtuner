package spec

// IsModelServer says whether a target type is a model server (vLLM, SGLang). servtuner sizes a model
// server as one server: copies of a model with nothing balancing between them are not a deployment it
// plans. Routers and APIs scale out behind a Service, so they are sized in replicas.
func (t TargetType) IsModelServer() bool {
	return t == TargetTypeVllm || t == TargetTypeSglang
}
