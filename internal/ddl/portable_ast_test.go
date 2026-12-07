//go:build astresearch

package ddl

import (
 "strings"
 "testing"
)

func TestASTPortableChecked(t *testing.T){
 t.Setenv("MODHOUSE_AST_CONSUMERS","1")
 sql:="CREATE TABLE k (s String) ENGINE=Kafka SETTINGS kafka_broker_list='broker:9092', kafka_topic_list='events', kafka_sasl_password='[HIDDEN]'"
 got,err:=PortableOfChecked("k","Kafka",sql,"CH_DB")
 if err!=nil{t.Fatal(err)}
 if len(got.Places)!=2||got.Places[0].Value!="broker:9092"||!got.Places[1].Required{t.Fatalf("unexpected classification: %+v",got)}
 sql="CREATE TABLE u (id UInt64) ENGINE=URL('https://example.invalid/?q=it''s&t=${X}', CSV)"
 got,err=PortableOfChecked("u","URL",sql,"CH_DB")
 if err!=nil{t.Fatal(err)}
 if len(got.Places)!=1||!got.Places[0].Required||got.Places[0].Value!=""{t.Fatalf("unexpected URL classification: %+v",got)}
 sql="CREATE DICTIONARY d (id UInt64) PRIMARY KEY id SOURCE(HTTP(URL 'https://example.invalid' FORMAT 'TSV' HEADERS(HEADER(NAME 'Authorization' VALUE 'synthetic-secret')))) LIFETIME(0) LAYOUT(FLAT())"
 got,err=PortableOfChecked("d","Dictionary",sql,"CH_DB")
 if err==nil||!strings.Contains(err.Error(),"nested dictionary SOURCE"){t.Fatalf("expected nested source refusal, got %v %+v",err,got)}
 if strings.Contains(err.Error(),"synthetic-secret"){t.Fatal("error leaked secret")}
 if _,err=PortableOfChecked("broken","Kafka","CREATE TABLE broken (","CH_DB");err==nil{t.Fatal("invalid input accepted")}
}
