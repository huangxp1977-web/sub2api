# Local Claude task classification

Disabled by default. To opt in at gateway startup, set both values (examples):

```yaml
gateway:
  reasoning_classifier_url: "http://127.0.0.1:11434/api/chat"
  reasoning_classifier_model: "your-local-classifier-model:tag"
```

The environment equivalents are `GATEWAY_REASONING_CLASSIFIER_URL` and
`GATEWAY_REASONING_CLASSIFIER_MODEL`. Clear either setting to disable routing.
The URL must use HTTP, a literal loopback IP (not `localhost`), an explicit port,
and the exact `/api/chat` path. Use a dedicated local Ollama instance/model.
The classifier gets one non-streaming call, with only user text as task data,
no gateway credentials or request metadata, no redirects or proxy, and a
2-second deadline. Only a complete assistant `direct_answer` label opts in;
failures and all other labels continue through ordinary routing.

Initial scope: canonical Anthropic `POST /v1/messages`, an exact unchanged
Claude model, one text-only user turn, and basic generation controls. System
prompts, conversation history, non-text blocks, forced tools, provider-managed
tools and unsupported fields stay on the ordinary route. Optional custom tool
declarations are stripped only on the Claude branch. Identity and SVG retain
precedence. The Claude branch uses existing identity admissions in the same
group, with the existing account gates, and does not require an ordinary
account-group binding. Validated externally configured API-key base URLs are
allowed for reasoning through the same adapter option used by identity; SVG
retains its native URL restrictions. No new pool is created. Only confirmed empty supply before a send returns to
ordinary routing with the original request; uncertain or attempted sends are
not replayed.

Synthetic classifier replies test the protocol contract, not the real model's
classification accuracy or any supplier's live compatibility.
