//go:build !astresearch

package ddl

func PortableOfChecked(object,engine,ddl,dbVar string)(Portable,error){
 return PortableOf(object,engine,ddl,dbVar),nil
}
