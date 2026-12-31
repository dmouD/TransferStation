-- 为每把客户密钥增加可调用模型范围。旧密钥沿用全部已开放模型，空数组也包括将来上架的模型。
-- 跟随密钥行锁更新，便于预扣时原子复查。下架不删除已有授权，防止最后一个型号下架后变成不限。
-- 按密钥主键读取，无需数组索引。旧版网关不会检查本列，回退前须排空请求并按更新指南处理受限密钥。
ALTER TABLE api_keys ADD COLUMN allowed_models text[] NOT NULL DEFAULT '{}'
    CHECK (cardinality(allowed_models) <= 100 AND array_position(allowed_models, NULL) IS NULL);
