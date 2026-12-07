//go:build !astresearch

package sqlfile

import "github.com/gchernikov/modhouse/internal/envsub"

func MisplacedChecked(st Statement,raw string,isVar func(envsub.Placeholder)bool)([]Misplacement,error){
 return Misplaced(st,isVar),nil
}
