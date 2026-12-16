// 糖果题原文：由脚本从上游仓库逐字节取出生成，请勿手工编辑（包括末尾换行与表格空格）。
//
// 来源：https://github.com/haowang02/codex-candy-eval 的 codex_candy_eval.py 中 CODEX_PROMPT，
// 提交 55905f38b5e20ef73eae6796f4eda7857fe26dbc（2026-10-27，「支持新模型的推理档位」），
// 取自 https://raw.githubusercontent.com/haowang02/codex-candy-eval/55905f38b5e20ef73eae6796f4eda7857fe26dbc/codex_candy_eval.py ，
// 与当日 main 分支内容一致。
package modeleval

// candyPrompt 原题全文（689 字节，SHA-256 见 candyPromptSHA256）。
const candyPrompt = `不使用任何外部工具回答以下问题：

在一个黑色的袋子里放有三种口味的糖果，每种糖果有两种不同的形状（圆形和五角星形，不同的形状靠手感可以分辨）。现已知不同口味的糖和不同形状的数量统计如下表。参赛者需要在活动前决定摸出的糖果数目，那么，最少取出多少个糖果才能保证手中同时拥有不同形状的苹果味和桃子味的糖？（同时手中有圆形苹果味匹配五角星桃子味糖果，或者有圆形桃子味匹配五角星苹果味糖果都满足要求）

        苹果味  桃子味  西瓜味
圆形       7      9      8
五角星形   7      6      4
`
