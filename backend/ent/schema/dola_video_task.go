package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// DolaVideoTask 持有 dola(seedance)异步视频生成任务的状态与产物引用。
//
// 为什么必须落库：dola 的生成链路是「提交 SSE 建会话 → 轮询 /im/chain/single
// → 产物直链」三段式，状态完全在上游，sub2api 侧没有可透传的 job 接口。
// /v1/videos 的 queued/in_progress/completed 语义必须由这张表承载。
//
// 删除策略：账务源保留
// 这张表是视频计费的依据（创建时记定价参数，完成时一次性扣费），
// 用户侧删除仅通过 user_deleted_at 从列表隐藏。
type DolaVideoTask struct {
	ent.Schema
}

func (DolaVideoTask) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Annotation{Table: "dola_video_tasks"},
	}
}

func (DolaVideoTask) Fields() []ent.Field {
	return []ent.Field{
		// task_id 是对外暴露的 job id(/v1/videos/{id})。
		field.String("task_id").MaxLen(64).Immutable(),
		field.Int64("user_id"),
		field.Int64("api_key_id").Optional().Nillable(),
		// account_id 是提交时真正建会话的 dola 账号；status/content 阶段必须复用
		// 同一个账号的 cookie 与 device 去轮询，换号会拿不到原会话。
		//
		// 注意不能加 Immutable：提交前先按候选池头号落库，失败转移后需要改绑到
		// 真正成功的那个号（不改绑的话轮询必然失败）。
		field.Int64("account_id"),
		// group_id 冗余记录，用于按分组对账与限额。
		field.Int64("group_id").Optional().Nillable(),

		// model 是对外模型名(dola-seedance-2.0 / dola-seedance-2.5)。
		field.String("model").MaxLen(128),
		// upstream_model 是映射后的上游键(seedance_v2.0 / seedance_v2.5)，
		// 每日额度计数按这个键统计。
		field.String("upstream_model").MaxLen(64).Default(""),
		field.String("prompt").SchemaType(map[string]string{dialect.Postgres: "text"}).Default(""),
		field.String("ratio").MaxLen(16).Default(""),
		field.Int("duration_seconds").Default(0),

		// status 取值与 OpenAI Videos API 对齐：queued/in_progress/completed/failed。
		field.String("status").MaxLen(32).Default("queued"),
		// conversation_id 是 dola 侧会话 id，轮询 /im/chain/single 必需。
		field.String("conversation_id").Optional().Nillable().MaxLen(64),
		// video_url 是上游产物直链（自带签名，不需要 cookie），content 端点直取。
		field.String("video_url").Optional().Nillable().SchemaType(map[string]string{dialect.Postgres: "text"}),
		field.String("vid").Optional().Nillable().MaxLen(128),
		field.Float("output_duration").Default(0),
		field.Int("width").Default(0),
		field.Int("height").Default(0),
		// size 是给客户端与计费档位用的 "WxH" 标签，由 width/height 归一。
		field.String("size").MaxLen(32).Default(""),
		// remaining_quota 是上游回复文本里抓到的「今日剩余额度」，
		// 只在成功出片后刷新，不能作为预跳过的依据。
		field.Int("remaining_quota").Default(-1),

		field.String("last_error_message").Optional().Nillable().SchemaType(map[string]string{dialect.Postgres: "text"}),
		// ── 计费快照（提交时写入，完成时用于定价）──
		//
		// 为什么存快照：完成观测发生在另一次 HTTP 请求（status/content），
		// 那时拿不到提交时的请求体。不存就只能按上游返回的粗粒度信息定价，
		// 分辨率/时长会算错。
		field.String("billing_model").MaxLen(128).Default(""),
		// created_at_utc_ms 是提交时刻（毫秒），作为定价时刻传入。
		// 用它而不是记录时刻：任务可能出片很久才被观测，按记录时刻会把
		// 定价锚在观测那一刻，与「谁发起的请求」无关。
		field.Int64("created_at_utc_ms").Default(0),
		// 计费分辨率标签（如 720p）。出片后以上游实际尺寸为准。
		field.String("billing_resolution").MaxLen(32).Default(""),
		// last_polled_at 是上次向上游发起轮询的时刻，用于节流：
		// dola 出片要 1-3 分钟（实测最长 562s），客户端若按 1s 轮询，
		// 单任务会打出上百次 /im/chain/single。低于最小间隔直接读库返回。
		field.Time("last_polled_at").Optional().Nillable().SchemaType(map[string]string{dialect.Postgres: "timestamptz"}),
		// poll_failures 连续轮询失败次数。上游把风控也归成临时错误，
		// 不计数的话风控 cookie 会让任务永远 in_progress。
		field.Int("poll_failures").Default(0),
		// billed 标记是否已结算，防止 content 端点重复观测时二次扣费。
		field.Bool("billed").Default(false),
		field.Time("billed_at").Optional().Nillable().SchemaType(map[string]string{dialect.Postgres: "timestamptz"}),
		// reversed 标记已结算的计费是否被冲正（管理员退款）。
		//
		// 为什么需要独立标记而不是复用 billed：两者的语义正交。
		// billed=true & reversed=false 是正常已结算；
		// billed=true & reversed=true 是「收过又退掉」。
		// 如果退款只是把 billed 置回 false，任务就会退化成「从未计费」，
		// 补扣清扫器会把它当成漏网任务**再扣一次** —— 退款反而变成扣款。
		//
		// 幂等由 ClaimReversal 的 CAS 保证（billed=true AND reversed=false）。
		field.Bool("reversed").Default(false),
		field.Time("reversed_at").Optional().Nillable().SchemaType(map[string]string{dialect.Postgres: "timestamptz"}),
		field.Time("user_deleted_at").Optional().Nillable().SchemaType(map[string]string{dialect.Postgres: "timestamptz"}),

		field.Time("created_at").Immutable().Default(time.Now).SchemaType(map[string]string{dialect.Postgres: "timestamptz"}),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now).SchemaType(map[string]string{dialect.Postgres: "timestamptz"}),
		field.Time("completed_at").Optional().Nillable().SchemaType(map[string]string{dialect.Postgres: "timestamptz"}),
	}
}

func (DolaVideoTask) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("task_id").Unique(),
		index.Fields("user_id", "created_at"),
		index.Fields("account_id", "status"),
		index.Fields("status"),
	}
}
