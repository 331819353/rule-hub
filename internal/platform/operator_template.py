def run(rows, params):
    """一句话说明这个算子做什么。

    rows：字典列表，一个字典是一行，键为字段名称，另有行号 _row。
          小数为 Decimal，整数为 int，日期为文本，空值为 None。
    params：参数取值，键为上方声明的参数名。
    返回：处理后的字典列表。逐行处理时原样保留 _row。
    """
    # 1. 需要模块时在方法内导入
    from decimal import Decimal

    # 2. 读取参数
    field = params.get("字段") or "金额"

    # 3. 处理数据
    result = []
    for row in rows:
        value = row.get(field)
        if value is None:
            continue
        result.append({**row, "结果": Decimal(value)})
    return result
