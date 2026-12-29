-- 053 本体身份层（REQ-649-35c6/M457-35c6，126 号 §3①）：
-- base_namespace＝导入捕获的概念命名空间（类 IRI 主导前缀——源 IRI 重建的拼接基）；
-- export_iri_mode＝per-本体导出 IRI 灰度开关（'' =现状 canonical 行为不变；'source'=源 IRI 重建
-- 优先、canonical 降兜底；'canonical'=显式锁 canonical）。存量零迁移：无值=现状行为。
ALTER TABLE ontology ADD COLUMN base_namespace TEXT NOT NULL DEFAULT '';
ALTER TABLE ontology ADD COLUMN export_iri_mode TEXT NOT NULL DEFAULT '';
