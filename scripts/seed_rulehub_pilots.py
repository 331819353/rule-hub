"""在既有 MOCK_APP 下装载 v3 试点。默认只输出 SQL，--apply 调用统一的本机 SQL 工具。"""

import argparse
from pathlib import Path
import re
import subprocess

import industry_fixtures as retail
import sbase_budget_fixtures as budget


def pilot_tables():
    """复用原案例的行构造方法，完全绕过旧脚本中的批量删表入口。"""
    yield from retail.retail_tables()
    for scope, tree in (("DOMESTIC", budget.DOMESTIC), ("OVERSEAS", budget.overseas_nodes())):
        cases = budget.all_cases(tree)
        yield budget.main_table("SB_REV_" + scope, "营业收入", tree, cases, "rev")
        yield budget.main_table("SB_PROFIT_" + scope, "利润", tree, cases, "profit")
        yield budget.trend_table("SB_PROFIT_TREND_" + scope, "单月利润趋势", tree, cases)


def statements():
    """检查实例和对象归属。只创建缺失的指定表，已有行不覆盖，数据量不符时停止。"""
    yield """WHENEVER SQLERROR EXIT FAILURE ROLLBACK
SET DEFINE OFF
SET FEEDBACK OFF
SET SERVEROUTPUT ON
BEGIN
  IF USER <> 'MOCK_APP' OR SYS_CONTEXT('USERENV','CURRENT_SCHEMA') <> 'MOCK_APP'
     OR UPPER(SYS_CONTEXT('USERENV','SERVICE_NAME')) <> 'FREEPDB1' THEN
    RAISE_APPLICATION_ERROR(-20000, 'Unexpected Oracle schema or service');
  END IF;
END;
/"""
    for lines in pilot_tables():
        original = re.fullmatch(r"CREATE TABLE ((?:RT|SB)_[A-Z_]+) \(", lines[0]).group(1)
        name = "RULEHUB_V3_" + original
        ddl = "\n".join(lines[:lines.index(");") + 1]).replace(original, name).rstrip(";")
        marker = "Rule Hub v3 " + original
        yield f"""DECLARE
  found NUMBER;
  owned NUMBER;
BEGIN
  SELECT COUNT(*) INTO found FROM user_objects WHERE object_name = '{name}';
  SELECT COUNT(*) INTO owned FROM user_tab_comments WHERE table_name = '{name}'
    AND table_type = 'TABLE' AND comments = '{marker}';
  IF found = 0 THEN
    EXECUTE IMMEDIATE q'~{ddl}~';
    EXECUTE IMMEDIATE q'~COMMENT ON TABLE {name} IS '{marker}'~';
  ELSIF owned <> 1 THEN
    RAISE_APPLICATION_ERROR(-20001, 'Existing object is not a Rule Hub pilot: {name}');
  END IF;
END;
/"""
        for line in lines:
            if line.startswith("COMMENT ON COLUMN " + original + "."):
                yield line.replace(original + ".", name + ".", 1)
        rows = [line.replace("INSERT INTO " + original, "INSERT INTO " + name, 1)
                for line in lines if line.startswith("INSERT INTO " + original + " VALUES ")]
        yield f"""DECLARE
  n NUMBER;
BEGIN
  SELECT COUNT(*) INTO n FROM {name};
  IF n = 0 THEN"""
        yield from ("    " + row for row in rows)
        yield f"""  END IF;
  SELECT COUNT(*) INTO n FROM {name};
  IF n <> {len(rows)} THEN
    RAISE_APPLICATION_ERROR(-20002, 'Unexpected pilot size: {name}');
  END IF;
  DBMS_OUTPUT.PUT_LINE('{name} ' || n);
END;
/
COMMIT;"""


def main():
    """显式指定写入时才连接已配置的 Oracle，不读写密码或创建临时数据库。"""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--apply", action="store_true")
    sql = "\n".join(statements()) + "\n"
    if parser.parse_args().apply:
        subprocess.run([Path.home() / ".config/local-mock-db/sql", "oracle"], input=sql, text=True, check=True)
    else:
        print(sql, end="")


if __name__ == "__main__":
    main()
