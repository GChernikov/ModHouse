//go:build !astresearch

package ddl

func Bind(target string, bound map[string]string, mask bool)(string,error){return bindLegacy(target,bound,mask)}
