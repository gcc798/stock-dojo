package infra

import "time"

// ShanghaiLocation 为全系统统一的 A 股业务时区（Asia/Shanghai，UTC+8）。
var ShanghaiLocation = time.FixedZone("Asia/Shanghai", 8*3600)

// ShanghaiNow 返回当前上海时间，供行情、调度、对账与所有数据源适配器统一使用。
func ShanghaiNow() time.Time {
	return time.Now().In(ShanghaiLocation)
}
