package schema

// 所有权：mods/catalog（M1；M0 先落表结构支撑 storefront 列表链路）

import (
	"context"
	"entgo.io/ent"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"fmt"
)

// Product 商品主表（《数据库架构设计.md》§4.1，字段精确对齐）。
type Product struct {
	ent.Schema
}

func (Product) Mixin() []ent.Mixin { return []ent.Mixin{TimeMixin{}, TenantMixin{}} }

func (Product) Fields() []ent.Field {
	return []ent.Field{
		field.Uint64("id"),
		field.String("product_kind").Default("standard"),
		field.String("delivery_kind").Default("card"),
		field.JSON("sms_product", map[string]string{}).Optional(),
		field.JSON("social_schema", map[string]any{}).Optional(),
		field.Uint64("category_id").Optional().Comment("分类（软外键，仅索引）"),
		field.Bool("category_protected").Default(false),
		field.String("name").MaxLen(1024),
		field.String("goods_type").Default("virtual"),
		field.String("product_property").Default("").MaxLen(16).Validate(func(v string) error {
			if v != "" && v != "virtual" && v != "physical" {
				return fmt.Errorf("商品属性无效")
			}
			return nil
		}).Comment("商品属性；goods_type 为旧客户端兼容镜像"),
		field.Bool("track_inventory").Default(true).Comment("实体商品是否管理数量库存；规格继承"),
		field.Bool("sales_visible").Default(true).Comment("是否向买家显示已售数量"),
		field.String("shipping_mode").Default("free"),
		field.Int64("shipping_fee").Default(0),
		field.JSON("shipping_countries", []string{}).Optional(),
		field.Int64("physical_stock").Default(0),
		field.String("slug").MaxLen(150).Comment("唯一标识"),
		field.Text("description").Optional().Comment("详情（服务端 sanitize 后存储）"),
		field.String("cover").MaxLen(255).Optional(),
		field.JSON("images", []string{}).Optional().Comment("详情图集"),
		field.Bool("cover_protected").Default(false),
		field.Bool("description_protected").Default(false),
		// 金额一律 int64 分（铁律 1）
		field.Int64("price").Default(0).Comment("售价（分）"),
		field.Int64("factory_price").Default(0).Comment("成本价（分，上游/自营成本快照）"),
		field.Int64("draft_premium").Default(0).Comment("预选卡密默认加价（分）"),
		field.JSON("member_price", map[string]int64{}).Optional().Comment("按会员等级价 {level_id: 分}"),
		field.Int64("points_required").Default(0).Comment("积分兑换价（分单位积分；0=不参与积分商城，P3-01）"),
		field.Enum("stock_type").Values("card", "url", "code").Default("card").Comment("卡密/链接/兑换码"),
		field.Bytes("direct_content").Optional().Comment("直发内容密文（url/code 商品：网盘链接/兑换码，AES-GCM AAD=product/subsite；同一内容发给每个买家"),
		field.Bool("stock_visible").Default(true).Comment("是否显示库存"),
		field.String("fulfillment_mode").Default("auto"),
		field.Int64("manual_stock").Default(-1).Comment("人工共享总额度（含已售及预占），-1不限"),
		field.Enum("delivery_mode").Values("status", "delete").Default("status").Comment("发货模式：标记/即删"),
		field.JSON("control_config", map[string]any{}).Optional().Comment("自定义控件配置（结构化控件走 product_controls 表，M1）"),
		field.Bool("dedup").Default(true).Comment("导入去重开关"),
		field.Int32("sort").Default(0),
		field.Bool("is_recommend").Default(false).Comment("运营推荐（storefront 首页推荐位 recommend_only 过滤；admin 商品表单可标）"),
		field.Int8("status").Default(1).Comment("1=上架 0=下架 2=隐藏（游客不可见会员可见）"),
		field.Uint64("upstream_source_id").Optional().Comment("货源连接（NULL=自营；M2）"),
		field.String("upstream_product_code").MaxLen(128).Optional().Comment("上游商品标识（M2）"),
		field.JSON("upstream_navigation", map[string]string{}).Optional().Comment("管理员商品直达信息，绑定原连接及对接码；不对外供货"),
		field.Time("upstream_synced_at").SchemaType(mysqlTime).Optional(),
		field.Bool("auto_listing").Default(false),
		field.String("listing_reason").Default("").MaxLen(40),
		field.Int8("listing_restore_status").Default(1),
		field.Int64("listing_changed_at").Default(0),
		field.Int64("listing_observed_at").Default(0),
		field.Int64("listing_zero_since").Default(0),
		field.Int32("listing_last_stock").Default(-2),
		field.Bool("listing_restocked").Default(false),
		field.String("listing_message").Default("").MaxRuneLen(200),
		field.Bool("is_locked").Default(false),
		field.Int64("lock_version").Default(0),
		field.Int64("plugin_rule_revision").Default(0).NonNegative().Comment("插件规则写入并发控制与购买加行锁"),
		field.Uint64("locked_by").Default(0),
		field.Time("locked_at").SchemaType(mysqlTime).Optional().Nillable(),
	}
}

// Keep legacy writers and the dedicated property column consistent at the storage boundary.
func (Product) Hooks() []ent.Hook {
	return []ent.Hook{func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
			property, hasProperty := m.Field("product_property")
			legacy, hasLegacy := m.Field("goods_type")
			p, _ := property.(string)
			g, _ := legacy.(string)
			if p != "" && g != "" && p != g && !m.Op().Is(ent.OpCreate) {
				return nil, fmt.Errorf("商品属性与旧类型不一致")
			}
			if p != "" {
				if err := m.SetField("goods_type", p); err != nil {
					return nil, err
				}
			} else if hasLegacy && g != "" {
				if err := m.SetField("product_property", g); err != nil {
					return nil, err
				}
			} else if m.Op().Is(ent.OpCreate) || hasProperty {
				if err := m.SetField("product_property", "virtual"); err != nil {
					return nil, err
				}
			}
			return next.Mutate(ctx, m)
		})
	}}
}

func (Product) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("subsite_id", "slug").Unique(),
		index.Fields("subsite_id", "category_id"),
		index.Fields("subsite_id", "status"),
		index.Fields("upstream_source_id"),
		// 货源同步幂等判据（UpsertUpstreamProduct 唯一索引兜底，防并发重复）
		index.Fields("subsite_id", "upstream_source_id", "upstream_product_code").Unique(),
	}
}

func (Product) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("skus", ProductSku.Type).Comment("多规格"),
		edge.To("cards", Card.Type).Comment("库存卡密（硬 FK）"),
	}
}

// ProductSku 多规格（《数据库架构设计.md》§4.1）。
type ProductSku struct {
	ent.Schema
}

func (ProductSku) Mixin() []ent.Mixin { return []ent.Mixin{TimeMixin{}, TenantMixin{}} }

func (ProductSku) Fields() []ent.Field {
	return []ent.Field{
		field.Uint64("id"),
		field.Uint64("product_id").Comment("所属商品（硬外键 → products）"),
		field.Int64("physical_stock").Default(0),
		field.String("name").MaxLen(100).Comment("规格名（如「月卡」）"),
		field.JSON("spec_values", map[string]string{}).Comment("规格值组合 {规格: 值}"),
		field.Int64("price").Optional().Comment("独立售价（分，NULL=继承商品价）"),
		field.Int64("cost").Optional().Comment("独立成本（分）"),
		field.String("fulfillment_mode").Default("follow"),
		field.Int32("stock_offset").Default(0).Comment("独立库存位"),
		field.String("upstream_sku_id").MaxLen(64).Optional().Comment("上游 SKU 标识（M2）"),
	}
}

func (ProductSku) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("product_id"),
		index.Fields("product_id", "name").Unique(),
	}
}

func (ProductSku) Edges() []ent.Edge {
	return []ent.Edge{
		// 硬外键 → products（核心聚合内）
		edge.From("product", Product.Type).
			Ref("skus").
			Field("product_id").
			Required().
			Unique(),
	}
}
