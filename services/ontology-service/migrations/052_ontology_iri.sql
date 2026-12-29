-- 052 本体声明 IRI（REQ-648-5db1/M456-5db1，126 号 §3②）：
-- owl:Ontology 声明主体捕获列——批量导入依赖自动绑定的匹配键（imports IRI ∩ 资产声明 IRI →
-- external_refs to_onto_id 仓内绑定）。存量默认空（=未捕获，不参与匹配，行为不变）；
-- REQ-649 身份层在本列之上扩 base_namespace/导出源 IRI 重建。
ALTER TABLE ontology ADD COLUMN ontology_iri TEXT NOT NULL DEFAULT '';
